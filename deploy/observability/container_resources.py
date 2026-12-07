#!/usr/bin/env python3
"""Publish complete, bounded project-container samples through node_exporter textfiles."""
import argparse
import fcntl
import json
import math
import os
from pathlib import Path
import re
import subprocess
import tempfile
import time


def docker_inventory():
    identities = subprocess.check_output(['docker', 'ps', '-q', '--no-trunc'], timeout=3).decode().split()
    if len(identities) > 128 or any(not re.fullmatch('[a-f0-9]{64}', item) for item in identities):
        raise ValueError('container inventory limit')
    if not identities:
        return []
    raw = subprocess.check_output(['docker', 'inspect', *identities], timeout=3)
    if len(raw) > 8 * 1024 * 1024:
        raise ValueError('container metadata limit')
    return json.loads(raw)


def select_containers(items, rules):
    selected = []
    counts = {rule['service']: 0 for rule in rules}
    if len(counts) != len(rules):
        raise ValueError('duplicate service rule')
    for item in items:
        if not item['State']['Running']:
            continue
        name = item['Name'].removeprefix('/')
        labels = item['Config'].get('Labels') or {}
        matches = []
        for rule in rules:
            if not re.fullmatch(rule['name_pattern'], name):
                continue
            if any(labels.get(key) != value for key, value in rule.get('labels', {}).items()):
                continue
            if rule.get('rollout_label'):
                journal = labels.get(rule['rollout_label'], '')
                if not journal.startswith(rule['rollout_root'] + '/') or '..' in Path(journal).parts:
                    continue
            if rule.get('image_id') and item['Image'] != rule['image_id']:
                continue
            matches.append(rule['service'])
        if len(matches) > 1:
            raise ValueError('ambiguous container scope')
        if matches:
            service = matches[0]
            counts[service] += 1
            selected.append({'id': item['Id'], 'container': name, 'service': service,
                             'pid': item['State']['Pid'], 'started_at': item['State']['StartedAt']})
    for rule in rules:
        if not 1 <= counts[rule['service']] <= rule.get('max_count', 1):
            raise ValueError('required container service missing or duplicated')
    if len(selected) > 64:
        raise ValueError('project container limit')
    return sorted(selected, key=lambda item: item['id'])


def read_cgroup(item, proc=Path('/proc'), cgroups=Path('/sys/fs/cgroup')):
    membership = (proc / str(item['pid']) / 'cgroup').read_text().splitlines()
    paths = [line[3:] for line in membership if line.startswith('0::')]
    if len(paths) != 1 or Path(paths[0]).name != 'docker-' + item['id'] + '.scope':
        raise ValueError('unexpected container cgroup identity')
    directory = cgroups / paths[0].lstrip('/')
    if not directory.resolve().is_relative_to(cgroups.resolve()):
        raise ValueError('cgroup outside root')
    before = directory.stat()
    cpu = dict(line.split() for line in (directory / 'cpu.stat').read_text().splitlines())
    sampled_at = time.monotonic()
    memory = int((directory / 'memory.current').read_text())
    memory_stats = dict(line.split() for line in (directory / 'memory.stat').read_text().splitlines())
    usage = int(cpu['usage_usec'])
    inactive = int(memory_stats['inactive_file'])
    after = directory.stat()
    if (before.st_dev, before.st_ino) != (after.st_dev, after.st_ino) or min(usage, memory, inactive) < 0:
        raise ValueError('cgroup sample changed identity or is invalid')
    return {'usage_usec': usage, 'monotonic': sampled_at, 'memory_current_bytes': memory,
            'memory_working_set_bytes': max(0, memory - inactive),
            'cgroup_identity': [after.st_dev, after.st_ino]}


def render_sample(containers, samples, previous, monotonic, timestamp, boot_id):
    lines = ['new_api_container_collection_success 1',
             f'new_api_container_collection_timestamp_seconds {timestamp:.6f}',
             f'new_api_container_expected_count {len(containers)}',
             f'new_api_container_observed_count {len(samples)}']
    if len(containers) != len(samples) or not containers:
        raise ValueError('incomplete sample')
    state = {'boot_id': boot_id, 'monotonic': monotonic, 'containers': {}}
    for item in containers:
        identity = item['id']
        sample = samples[identity]
        labels = ','.join(key + '=' + json.dumps(value) for key, value in
                          [('container', item['container']), ('container_id', identity), ('service', item['service'])])
        old = previous.get('containers', {}).get(identity)
        elapsed = sample['monotonic'] - old.get('monotonic', sample['monotonic']) if old else 0
        ready = bool(old and previous.get('boot_id') == boot_id and 0 < elapsed <= 30
                     and old['started_at'] == item['started_at']
                     and old['cgroup_identity'] == sample['cgroup_identity']
                     and sample['usage_usec'] >= old['usage_usec'])
        lines += [f'new_api_container_present{{{labels}}} 1',
                  f'new_api_container_cpu_ready{{{labels}}} {int(ready)}',
                  f'new_api_container_memory_current_bytes{{{labels}}} {sample["memory_current_bytes"]}',
                  f'new_api_container_memory_working_set_bytes{{{labels}}} {sample["memory_working_set_bytes"]}']
        if ready:
            cores = (sample['usage_usec'] - old['usage_usec']) / (elapsed * 1_000_000)
            if not math.isfinite(cores):
                raise ValueError('invalid CPU sample')
            lines.append(f'new_api_container_cpu_cores{{{labels}}} {cores:.9g}')
        state['containers'][identity] = {**sample, 'started_at': item['started_at']}
    return '\n'.join(lines) + '\n', state


def atomic_write(path, content, mode):
    descriptor, name = tempfile.mkstemp(prefix='.' + path.name + '.', dir=path.parent)
    try:
        with os.fdopen(descriptor, 'w') as output:
            os.fchmod(output.fileno(), mode)
            output.write(content)
            output.flush()
            os.fsync(output.fileno())
        os.replace(name, path)
    finally:
        if os.path.exists(name):
            os.unlink(name)


def collect(config, state_path, output_path, inventory=docker_inventory, reader=read_cgroup):
    started = time.monotonic()
    try:
        previous = json.loads(state_path.read_text()) if state_path.exists() else {}
        first = select_containers(inventory(), config['services'])
        samples = {item['id']: reader(item) for item in first}
        second = select_containers(inventory(), config['services'])
        if first != second or time.monotonic() - started > 7:
            raise ValueError('container inventory changed or collection exceeded budget')
        text, state = render_sample(first, samples, previous, time.monotonic(), time.time(),
                                    Path('/proc/sys/kernel/random/boot_id').read_text().strip())
        atomic_write(state_path, json.dumps(state) + '\n', 0o600)
        atomic_write(output_path, text, 0o644)
        return True
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError):
        # Replace the whole file: partial or stale per-container values cannot form a total.
        atomic_write(output_path, 'new_api_container_collection_success 0\n'
                     f'new_api_container_collection_timestamp_seconds {time.time():.6f}\n', 0o644)
        return False


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--config', type=Path, required=True)
    parser.add_argument('--state', type=Path, required=True)
    parser.add_argument('--output', type=Path, required=True)
    args = parser.parse_args()
    config = json.loads(args.config.read_text())
    if config.get('version') != 1 or not 1 <= len(config['services']) <= 32:
        raise ValueError('unsupported container scope')
    with args.state.with_suffix('.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if not collect(config, args.state, args.output):
            raise SystemExit('container resource collection incomplete')


if __name__ == '__main__':
    main()
