#!/usr/bin/env python3
"""Read kubelet's actual cAdvisor timestamps; never infer freshness from values."""
import argparse
import json
import math
from pathlib import Path
import re
import statistics
import subprocess
import time


def labels(text):
    return {k: json.loads('"' + v + '"') for k, v in
            re.findall(r'(\w+)="((?:\\.|[^"\\])*)"', text)}


def timestamps(text):
    result = {}
    for line in text.splitlines():
        match = re.fullmatch(r'container_cpu_usage_seconds_total\{(.*)\}\s+\S+\s+(\d+)', line)
        if not match:
            continue
        tags = labels(match[1])
        if tags.get('namespace') != 'open5gs' or not tags.get('pod') or tags.get('container') == 'POD':
            continue
        key = (tags['pod'], tags.get('container', ''), tags.get('id', ''))
        result[key] = int(match[2]) / 1000
    return result


def summary(values):
    ordered = sorted(values)
    return {'count': len(values), 'median_seconds': statistics.median(ordered) if ordered else None,
            'p95_seconds': ordered[max(0, math.ceil(.95 * len(ordered))-1)] if ordered else None}


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--samples', type=int, default=121)
    p.add_argument('--interval', type=float, default=1)
    p.add_argument('--output', type=Path, required=True)
    args = p.parse_args()
    if args.samples < 30 or args.interval <= 0:
        p.error('at least 30 reads and a positive interval are required')
    context = subprocess.check_output(['kubectl', 'config', 'current-context'], text=True).strip()
    if context != 'open5gs-lab':
        p.error('requires open5gs-lab context')
    histories, rows, intervals, reads, errors = {}, [], [], [], []
    epoch = time.monotonic()
    for index in range(args.samples):
        time.sleep(max(0, epoch + index * args.interval - time.monotonic()))
        observed = time.time()
        reads.append(observed)
        try:
            text = subprocess.check_output(['kubectl', '--context', 'open5gs-lab', 'get', '--raw',
                '/api/v1/nodes/open5gs-lab/proxy/metrics/cadvisor'], text=True, timeout=15)
            current = timestamps(text)
            rows.append({'read_at': observed, 'series': len(current)})
            for key, stamp in current.items():
                history = histories.setdefault(key, [])
                if history and stamp < history[-1]:
                    errors.append({'read_at': observed, 'error': 'source timestamp regressed', 'pod': key[0]})
                if not history or stamp != history[-1]:
                    if history and stamp > history[-1]:
                        intervals.append(stamp - history[-1])
                    history.append(stamp)
        except (subprocess.SubprocessError, OSError) as exc:
            errors.append({'read_at': observed, 'error': str(exc)})
    per_series = []
    for key, history in sorted(histories.items()):
        per_series.append({'pod': key[0], 'container': key[1], 'identity': key[2],
                           'source_timestamps': history,
                           **summary([b-a for a, b in zip(history, history[1:]) if b > a])})
    report = {'schema_version': 1, 'endpoint': '/metrics/cadvisor', 'context': context,
              'namespace': 'open5gs', 'requested_interval_seconds': args.interval,
              'read_intervals': summary([b-a for a, b in zip(reads, reads[1:])]),
              'source_intervals': summary(intervals), 'series': per_series, 'reads': rows, 'errors': errors,
              'meets_2s': bool(per_series) and not errors and all(
                  s['count'] >= 5 and s['p95_seconds'] <= 2.2 for s in per_series)}
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(report, indent=2) + '\n')
    print(json.dumps({k: report[k] for k in ('source_intervals', 'read_intervals', 'meets_2s')}))


if __name__ == '__main__':
    main()
