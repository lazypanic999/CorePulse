#!/usr/bin/env python3
"""Read-only packet-path qualification; never reset/relabel a failed observation."""
import argparse
import json
from pathlib import Path
import subprocess
import time


def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--binary',required=True)
    p.add_argument('--duration',type=int,default=600)
    p.add_argument('--output',type=Path,required=True)
    args=p.parse_args()
    args.output.parent.mkdir(parents=True,exist_ok=True)
    start=time.monotonic()
    count=0
    with args.output.open('w') as stream:
        while time.monotonic()-start<args.duration:
            result=subprocess.run([args.binary,'verify-service'],capture_output=True,text=True,timeout=45)
            try:
                probe=json.loads(result.stdout)
            except ValueError:
                probe={'status':'unavailable','error':result.stderr}
            row={'observed_at':time.time(),'elapsed_seconds':time.monotonic()-start,'probe':probe}
            stream.write(json.dumps(row)+'\n');stream.flush()
            count+=1
            if result.returncode or probe.get('status')!='healthy':
                raise SystemExit('Packet-path qualification failed; observation retained')
            time.sleep(5)
    print(json.dumps({'healthy_observations':count,'duration_seconds':time.monotonic()-start}))


if __name__=='__main__':
    main()
