"""Generate semantic promtool cases from the shipped per-request Token panels.

python3 tokens.py gateway.json token-tests.json
promtool test rules token-tests.json
"""
import argparse
import json
from pathlib import Path


KINDS = {
    'input': '输入 Token',
    'output': '输出 Token',
    'cache_read': '缓存读取 Token',
    'cache_write': '缓存写入 Token',
}


def samples(node, count, tokens, pattern=(0, 1, 2, 3, 4, 5), model='deepseek', channel='2', slot='main'):
    """Each step adds count requests with the given recorded token quantities."""
    labels = f'node="{node}",slot="{slot}",model="{model}",channel="{channel}"'
    result = []
    for kind, amount in tokens.items():
        fields = {'_count': count, '_sum': count * amount}
        for suffix, increment in fields.items():
            result.append({
                'series': f'new_api_request_tokens{suffix}{{{labels},kind="{kind}"}}',
                'values': ' '.join(str(increment * step) for step in pattern),
            })
        for bound in (0, 100, 1000, '+Inf'):
            increment = count if bound == '+Inf' or amount <= bound else 0
            result.append({
                'series': f'new_api_request_tokens_bucket{{{labels},kind="{kind}",le="{bound}"}}',
                'values': ' '.join(str(increment * step) for step in pattern),
            })
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('dashboard', type=Path)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    panels = {panel['title']: panel for panel in json.loads(args.dashboard.read_text())['panels']}
    home_tokens = dict(zip(KINDS, (100, 10, 0, 0)))
    us2_tokens = dict(zip(KINDS, (1000, 100, 100, 0)))
    home = samples('ran-110', 9, home_tokens)
    us2 = samples('ran-us2', 1, us2_tokens, slot='blue')
    # Nine small requests and one large request: averaging node quantiles is wrong.
    pooled = {'input': (190, 550, 910), 'output': (19, 95, 99), 'cache_read': (10, 50, 90), 'cache_write': (0, 0, 0)}
    only_us2 = {'input': (1000, 955, 991), 'output': (100, 95, 99), 'cache_read': (100, 95, 99), 'cache_write': (0, 0, 0)}
    empty = dict.fromkeys(KINDS)
    zero = {kind: (0, 0, 0) for kind in KINDS}
    all_filters = {'node': '.*', 'model': '.*', 'channel': '.*'}
    cases = [
        ('request-weighted node and slot aggregation, with distinct token kinds', home + us2, all_filters, pooled, pooled),
        ('node filter excludes the other host', home + us2, {**all_filters, 'node': 'ran-us2'}, only_us2, only_us2),
        ('model channel and gateway slot filters exclude unrelated series', home + us2
         + samples('ran-110', 9, us2_tokens, model='other')
         + samples('ran-110', 9, us2_tokens, channel='9')
         + samples('ran-110', 9, us2_tokens, slot='unrelated'),
         {**all_filters, 'model': 'deepseek', 'channel': '2'}, pooled, pooled),
        ('real zero token observations stay zero', samples('ran-110', 1, dict.fromkeys(KINDS, 0)), all_filters, zero, zero),
        ('missing usage stays absent', [], all_filters, empty, empty),
        ('initialized counters without requests stay absent', samples('ran-110', 0, home_tokens), all_filters, empty, empty),
        ('missing token kinds are not fabricated', samples('ran-110', 9, {'input': 100}) + samples('ran-us2', 1, {'input': 1000}),
         all_filters, {**empty, 'input': pooled['input']}, {**empty, 'input': pooled['input']}),
        ('idle at the end hides empty rolling windows but retains the full interval',
         samples('ran-110', 9, home_tokens, pattern=(0, 1, 2, 2, 2, 2))
         + samples('ran-us2', 1, us2_tokens, pattern=(0, 1, 2, 2, 2, 2)),
         all_filters, pooled, empty),
        ('counter resets preserve request-weighted distributions',
         samples('ran-110', 9, home_tokens, pattern=(0, 1, 2, 0, 1, 2))
         + samples('ran-us2', 1, us2_tokens, pattern=(0, 1, 2, 0, 1, 2)),
         all_filters, pooled, pooled),
        ('whole interval does not take the last window or average window quantiles',
         samples('ran-110', 9, home_tokens, pattern=(1, 2, 3, 3, 3, 3))
         + samples('ran-us2', 1, us2_tokens, pattern=(1, 1, 1, 2, 3, 4)),
         all_filters,
         {'input': (325, 820, 964), 'output': (32.5, 95, 99), 'cache_read': (25, 80, 96), 'cache_write': (0, 0, 0)},
         only_us2),
    ]
    fixture = {'rule_files': [], 'evaluation_interval': '1m', 'fuzzy_compare': True, 'tests': []}
    for name, series, filters, interval_values, rolling_values in cases:
        tests = []
        for kind, title in KINDS.items():
            for suffix, expected in [(' · 区间分布', interval_values), (' · 请求分布', rolling_values)]:
                panel = panels[title + suffix]
                targets = {target['refId']: target for target in panel['targets']}
                for index, ref in enumerate(('A', 'B', 'C')):
                    target = targets[ref]
                    assert target['instant'] == (suffix == ' · 区间分布')
                    assert target['range'] == (suffix == ' · 请求分布')
                    expression = target['expr']
                    for key, value in filters.items():
                        expression = expression.replace('${' + key + ':regex}', value)
                    expression = expression.replace('$__rate_interval', '3m').replace('$__range', '5m')
                    assert '$' not in expression, 'Unsubstituted dashboard variable'
                    values = [] if expected[kind] is None else [{'labels': '{}', 'value': expected[kind][index]}]
                    if values and values[0]['value'] != 0:
                        # rate + histogram interpolation can exceed fuzzy_compare's one-bit allowance.
                        expression = f"abs(({expression}) - {values[0]['value']}) < bool 1e-9"
                        values[0]['value'] = 1
                    tests.append({'expr': expression, 'eval_time': '5m', 'exp_samples': values})
        fixture['tests'].append({'name': name, 'interval': '1m', 'input_series': series, 'promql_expr_test': tests})
    with args.output.open('x') as output:
        json.dump(fixture, output, ensure_ascii=False, indent=2)
        output.write('\n')


if __name__ == '__main__':
    main()
