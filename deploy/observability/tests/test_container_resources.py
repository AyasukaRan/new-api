import copy
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest

SPEC = importlib.util.spec_from_file_location('container_resources', Path(__file__).parents[1] / 'container_resources.py')
collector = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(collector)


def container(identity='a', name='new-api-us2-blue-4aa3f4353-12345678', running=True):
    return {'Id': identity * 64, 'Name': '/' + name, 'Image': 'sha256:' + 'f' * 64,
            'State': {'Running': running, 'Pid': 123, 'StartedAt': '2026-12-07T00:00:00Z'},
            'Config': {'Labels': {'io.new-api.satellite-rollout': '/data/new-api-us2/rollout/release/state.json'}}}


RULE = {'service': 'gateway', 'name_pattern': r'new-api-us2-(blue|green)-[a-f0-9]{9}-[a-f0-9]{8}',
        'rollout_label': 'io.new-api.satellite-rollout', 'rollout_root': '/data/new-api-us2/rollout', 'max_count': 4}
SAMPLE = {'usage_usec': 1000000, 'monotonic': 10, 'memory_current_bytes': 100, 'memory_working_set_bytes': 70,
          'cgroup_identity': [1, 2]}


class ContainerResourceTests(unittest.TestCase):
    def test_scope_includes_running_drain_and_excludes_preview_or_foreign_identity(self):
        app = container()
        drain = container('b', 'new-api-us2-green-4aa3f4353-12345678')
        preview = container('c', 'new-api-us2-preview')
        stopped = container('d', running=False)
        wrong = container('e')
        wrong['Config']['Labels']['io.new-api.satellite-rollout'] = '/data/foreign/state.json'
        selected = collector.select_containers([app, drain, preview, stopped, wrong], [RULE])
        self.assertEqual([item['id'] for item in selected], ['a' * 64, 'b' * 64])
        with self.assertRaises(ValueError):
            collector.select_containers([preview, wrong], [RULE])

    def test_compose_and_legacy_image_identities_are_required(self):
        item = container(name='new-api-ran-postgres')
        rule = {'service': 'postgres', 'name_pattern': 'new-api-ran-postgres',
                'labels': {'com.docker.compose.project': 'new-api-ran', 'com.docker.compose.service': 'postgres'}}
        with self.assertRaises(ValueError):
            collector.select_containers([item], [rule])
        item['Config']['Labels'].update(rule['labels'])
        self.assertEqual(len(collector.select_containers([item], [rule])), 1)
        rule['image_id'] = 'sha256:' + 'e' * 64
        with self.assertRaises(ValueError):
            collector.select_containers([item], [rule])

    def test_cpu_requires_two_real_samples_and_preserves_true_zero(self):
        items = collector.select_containers([container()], [RULE])
        samples = {'a' * 64: SAMPLE}
        text, state = collector.render_sample(items, samples, {}, 10, 100, 'boot')
        self.assertIn('new_api_container_cpu_ready{', text)
        self.assertNotIn('new_api_container_cpu_cores{', text)
        # Re-reading the published file does not advance state or create a CPU observation.
        duplicate, _ = collector.render_sample(items, samples, state, 10, 100, 'boot')
        self.assertNotIn('new_api_container_cpu_cores{', duplicate)
        samples = {'a' * 64: {**SAMPLE, 'monotonic': 20}}
        text, _ = collector.render_sample(items, samples, state, 20, 110, 'boot')
        self.assertRegex(text, r'new_api_container_cpu_cores\{[^\n]+\} 0\n')
        changed = {'a' * 64: {**SAMPLE, 'monotonic': 20, 'usage_usec': 6000000}}
        # Slow inventory completion cannot change a container's actual sample interval.
        text, _ = collector.render_sample(items, changed, state, 27, 117, 'boot')
        self.assertRegex(text, r'new_api_container_cpu_cores\{[^\n]+\} 0.5\n')
        for now, boot, value in ((45, 'boot', changed), (20, 'reboot', changed),
                                  (20, 'boot', {'a' * 64: {**SAMPLE, 'usage_usec': 0}}),
                                  (20, 'boot', {'a' * 64: {**SAMPLE, 'cgroup_identity': [1, 3]}})):
            with self.subTest(now=now, boot=boot, value=value):
                value = {key: {**sample, 'monotonic': now} for key, sample in value.items()}
                text, _ = collector.render_sample(items, value, state, now, 110, boot)
                self.assertNotIn('new_api_container_cpu_cores{', text)

    def test_stopped_container_is_absent_and_new_container_cpu_is_unknown(self):
        first = collector.select_containers([container()], [RULE])
        _, state = collector.render_sample(first, {'a' * 64: SAMPLE}, {}, 10, 100, 'boot')
        second = collector.select_containers([container(running=False), container('b')], [RULE])
        text, next_state = collector.render_sample(second, {'b' * 64: SAMPLE}, state, 20, 110, 'boot')
        self.assertNotIn('a' * 64, text)
        self.assertNotIn('new_api_container_cpu_cores{', text)
        self.assertEqual(set(next_state['containers']), {'b' * 64})

    def test_cgroup_identity_and_working_set(self):
        with tempfile.TemporaryDirectory() as root:
            root = Path(root)
            proc, groups = root / 'proc', root / 'cgroup'
            (proc / '123').mkdir(parents=True)
            item = collector.select_containers([container()], [RULE])[0]
            scope = '/system.slice/docker-' + item['id'] + '.scope'
            directory = groups / scope.lstrip('/')
            directory.mkdir(parents=True)
            (proc / '123/cgroup').write_text('0::' + scope + '\n')
            (directory / 'cpu.stat').write_text('usage_usec 123456\nuser_usec 123000\n')
            (directory / 'memory.current').write_text('100\n')
            (directory / 'memory.stat').write_text('anon 60\ninactive_file 30\n')
            result = collector.read_cgroup(item, proc, groups)
            self.assertEqual(result['memory_working_set_bytes'], 70)
            (directory / 'memory.stat').write_text('inactive_file 150\n')
            self.assertEqual(collector.read_cgroup(item, proc, groups)['memory_working_set_bytes'], 0)
            (proc / '123/cgroup').write_text('0::/unrelated.scope\n')
            with self.assertRaises(ValueError):
                collector.read_cgroup(item, proc, groups)

    def test_incomplete_changed_or_unreadable_inventory_never_publishes_partial_sum(self):
        for mode in ('permission', 'restart', 'missing', 'corrupt_state'):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as root:
                root = Path(root)
                state, output = root / 'state.json', root / 'resources.prom'
                original = 'invalid json\n' if mode == 'corrupt_state' else '{}\n'
                state.write_text(original)
                output.write_text('new_api_container_collection_success 1\nold_value 100\n')
                first = container()
                later = copy.deepcopy(first)
                if mode == 'restart':
                    later['State']['StartedAt'] = '2026-12-07T00:00:01Z'
                snapshots = iter([[first], [] if mode == 'missing' else [later]])

                def read(_):
                    if mode == 'permission':
                        raise PermissionError('unreadable cgroup')
                    return SAMPLE

                passed = collector.collect({'services': [RULE]}, state, output, lambda: next(snapshots), read)
                self.assertFalse(passed)
                self.assertNotIn('old_value', output.read_text())
                self.assertNotIn('new_api_container_present', output.read_text())
                self.assertIn('collection_success 0', output.read_text())
                self.assertEqual(state.read_text(), original)


if __name__ == '__main__':
    unittest.main()
