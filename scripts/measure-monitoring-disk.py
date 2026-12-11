#!/usr/bin/env python3
"""Read only monitoring-pod storage evidence until a campaign finishes."""
import argparse
import json
from pathlib import Path
import subprocess
import time


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('campaign', type=Path)
    args = parser.parse_args()
    with (args.campaign/'monitoring-disk.jsonl').open('a') as stream:
        for _ in range(240):  # bounded two-hour observation, no mutations
            row = {'at': time.time()}
            try:
                raw = subprocess.check_output(['kubectl', '--context', 'open5gs-lab', 'get', '--raw',
                    '/api/v1/nodes/open5gs-lab/proxy/stats/summary'], text=True, timeout=20)
                pods = json.loads(raw)['pods']
                row['pods'] = [p for p in pods if p['podRef']['namespace'] == 'corepulse-monitoring']
            except (subprocess.SubprocessError, ValueError, KeyError) as exc:
                row['error'] = str(exc)
            stream.write(json.dumps(row)+'\n')
            stream.flush()
            manifest = json.loads((args.campaign/'campaign-manifest.json').read_text())
            if manifest.get('status') in ('completed', 'failed'):
                break
            time.sleep(30)


if __name__ == '__main__':
    main()
