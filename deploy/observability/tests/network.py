"""Generate semantic promtool cases from the shipped network panel queries.

python3 network.py gateway.json network-tests.json
promtool test rules network-tests.json
"""
import argparse
import json
from pathlib import Path


def samples(node, receive=6000, transmit=12000, up=1, success=1, reset=False, job='new_api_node_network'):
    labels = f'job="{job}",node="{node}",instance="{node}:19100"'
    result = [
        {'series': f'up{{{labels}}}', 'values': f'1+0x4 {up}'},
        {'series': f'node_scrape_collector_success{{{labels},collector="netdev"}}', 'values': f'1+0x4 {success}'},
    ]
    for direction, step in [('receive', receive), ('transmit', transmit)]:
        values = ' '.join(str(step * amount) for amount in (1, 2, 1, 2, 3, 4)) if reset else f'{step}+{step}x5'
        if not up or not success:
            values = f'{step}+{step}x4 stale'
        result.append({'series': f'node_network_{direction}_bytes_total{{{labels},device="eth0"}}', 'values': values})
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('dashboard', type=Path)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    dashboard = json.loads(args.dashboard.read_text())
    panels = {panel['title']: panel for panel in dashboard['panels']}
    queries = [target['expr'] for title in ('节点网络收发速率', '区间网络流量') for target in panels[title]['targets']]
    expected_home = [100, 200, 30000, 60000]
    expected_us2 = [50, 75, 15000, 22500]
    home = samples('ran-110')
    us2 = samples('ran-us2', receive=3000, transmit=4500)
    cases = [
        ('nodes are separate and application collectors are excluded', home + us2 + samples('ran-110', job='new_api_home'), '.*', {'ran-110': expected_home, 'ran-us2': expected_us2}),
        ('node filter excludes the other host', home + us2, 'ran-us2', {'ran-us2': expected_us2}),
        ('healthy idle counters are real zero', samples('ran-110', receive=0, transmit=0), '.*', {'ran-110': [0, 0, 0, 0]}),
        ('missing counters remain absent', [], '.*', {}),
        ('failed scrape hides current speed but retains observed interval traffic', samples('ran-110', up=0), '.*', {'ran-110': [None, None, 30000, 60000]}),
        ('failed collector is not reported as idle', samples('ran-110', success=0), '.*', {'ran-110': [None, None, 30000, 60000]}),
        ('counter reset retains traffic instead of going negative', samples('ran-110', reset=True), '.*', {'ran-110': expected_home}),
    ]
    fixture = {'rule_files': [], 'evaluation_interval': '1m', 'fuzzy_compare': True, 'tests': []}
    for name, series, node, expected in cases:
        tests = []
        for index, query in enumerate(queries):
            expression = query.replace('${node:regex}', node).replace('$__rate_interval', '3m').replace('$__range', '5m')
            assert '$' not in expression, 'Unsubstituted dashboard variable'
            values = [{'labels': f'{{node="{key}"}}', 'value': result[index]} for key, result in expected.items() if result[index] is not None]
            tests.append({'expr': expression, 'eval_time': '5m', 'exp_samples': values})
        fixture['tests'].append({'name': name, 'interval': '1m', 'input_series': series, 'promql_expr_test': tests})
    with args.output.open('x') as output:
        json.dump(fixture, output, ensure_ascii=False, indent=2)
        output.write('\n')


if __name__ == '__main__':
    main()
