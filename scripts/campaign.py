#!/usr/bin/env python3
"""Plan/run a guarded lab campaign and persist rate features as CSV + manifests."""
import argparse
from datetime import datetime
import hashlib
import json
import math
import os
from pathlib import Path
import subprocess
import threading
import time
import urllib.parse
import urllib.request
import uuid

from campaign_data import FEATURES, METRICS, Features, evaluate, export, quantiles

ROOT = Path(__file__).resolve().parent.parent


def timestamp(value):
    if not value:
        return None
    return datetime.fromisoformat(value.replace('Z', '+00:00')).timestamp()


def save(path, data):
    temp = path.with_suffix(path.suffix+'.tmp')
    temp.write_text(json.dumps(data, indent=2, allow_nan=False)+'\n')
    temp.replace(path)


def digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


class Prometheus:
    def __init__(self, url):
        parsed = urllib.parse.urlparse(url)
        if parsed.scheme != 'http' or parsed.hostname not in ('127.0.0.1', 'localhost', '::1'):
            raise ValueError('use a loopback Prometheus port-forward')
        self.url = url.rstrip('/')
        names = '|'.join(('container_cpu_usage_seconds_total', 'container_memory_working_set_bytes', *METRICS))
        self.selector = '{__name__=~"'+names+'",job=~"corepulse-cadvisor|open5gs-.*"}'

    def query(self, query):
        address = self.url+'/api/v1/query?'+urllib.parse.urlencode({'query': query})
        with urllib.request.urlopen(address, timeout=3) as response:
            result = json.load(response)
        if result.get('status') != 'success' or result['data']['resultType'] != 'vector':
            raise ValueError('Prometheus did not return a vector')
        return result['data']['result']

    def read(self):
        expression = 'label_replace('+self.selector+',"metric","$1","__name__","(.*)")'
        # One evaluation snapshot for values, source timestamps and availability;
        # separate requests could straddle a scrape and pair the wrong values.
        values = 'label_replace('+expression+',"observation","value","metric",".*")'
        times = 'label_replace(timestamp('+expression+'),"observation","source_at","metric",".*")'
        health = 'label_replace(label_replace(up{job=~"corepulse-cadvisor|open5gs-.*"},"metric","up","job",".*"),"observation","up","metric",".*")'
        combined = self.query(values+' or '+times+' or '+health)
        parts = {'value': [], 'source_at': [], 'up': []}
        for item in combined:
            tags = dict(item['metric'])
            field = tags.pop('observation')
            parts[field].append(dict(item, metric=tags))
        rows, stamps = parts['value'], parts['source_at']
        def key(tags):
            return tuple(sorted((k, v) for k, v in tags.items() if k != '__name__'))
        source = {key(r['metric']): float(r['value'][1]) for r in stamps}
        up = {r['metric']['job']: float(r['value'][1]) == 1 for r in parts['up']}
        samples = [{'labels': r['metric'], 'value': float(r['value'][1]), 'source_at': source[key(r['metric'])]}
                   for r in rows if key(r['metric']) in source]
        return samples, up


class Recorder:
    def __init__(self, prom, binary, directory, interval):
        self.prom, self.binary, self.directory, self.interval = prom, binary, directory, interval
        self.stop = threading.Event()
        self.rows, self.probes, self.load = [], [], []
        self.run_id = None
        self.probe = None
        self.lock = threading.Lock()
        self.error = None
        self.threads = []

    def start(self):
        for function in (self.collect, self.check_probe, self.overhead, self.disk_usage):
            thread = threading.Thread(target=self.guarded, args=(function,), daemon=True)
            self.threads.append(thread)
            thread.start()

    def guarded(self, function):
        try:
            function()
        except Exception as exc:
            self.error = str(exc)
            self.stop.set()

    def collect(self):
        features = Features(max_age=6)
        schedule = time.monotonic()
        with (self.directory/'observations.jsonl').open('a') as stream:
            while not self.stop.is_set():
                with self.lock:
                    run_id, probe, at = self.run_id, self.probe, time.time()
                error = None
                try:
                    samples, up = self.prom.read()
                    # A cAdvisor outage is collector missingness, not a fault.
                    values, source_times = features.extract(samples, at, up) if up.get('corepulse-cadvisor') else ({}, {})
                except (OSError, ValueError, KeyError) as exc:
                    samples, up, values, source_times, error = [], {}, {}, {}, str(exc)
                collector_missing = not up.get('corepulse-cadvisor', False) or not any(
                    name.endswith(('_cpu_cores', '_memory_bytes')) for name in values)
                if collector_missing:
                    values, source_times = {}, {}
                row = {'at': at, 'run_id': run_id, 'features': values, 'source_at': source_times,
                       'source_up': up, 'metric_samples': samples, 'collector_missing': collector_missing, 'probe': probe, 'error': error}
                stream.write(json.dumps(row, allow_nan=False)+'\n')
                stream.flush()
                self.rows.append(row)
                schedule += self.interval
                self.stop.wait(max(0, schedule-time.monotonic()))

    def check_probe(self):
        while not self.stop.is_set():
            result = subprocess.run([self.binary, 'verify-service'], capture_output=True, text=True, timeout=45)
            try:
                raw = json.loads(result.stdout)
                at = timestamp(raw.get('checked_at'))
                status = raw.get('status')
                if status not in ('healthy', 'degraded') or at is None:
                    status, at = 'unknown', time.time()
                probe = {'at': at, 'completed_at': time.time(), 'status': status, 'sent': raw.get('sent'), 'received': raw.get('received')}
            except (ValueError, TypeError):
                probe = {'at': time.time(), 'status': 'unknown'}
            with self.lock:
                self.probe = probe
            self.probes.append(probe)
            self.stop.wait(2)

    def overhead(self):
        while not self.stop.is_set():
            result = subprocess.run(['kubectl', '--context', 'open5gs-lab', 'get', '--raw',
                '/apis/metrics.k8s.io/v1beta1/namespaces/corepulse-monitoring/pods'], capture_output=True, text=True, timeout=20)
            try:
                raw = json.loads(result.stdout)
            except ValueError:
                raw = {'unavailable': True}
            self.load.append({'at': time.time(), 'metrics_api': raw})
            self.stop.wait(10)

    def disk_usage(self):
        with (self.directory/'monitoring-disk.jsonl').open('a') as stream:
            while not self.stop.is_set():
                row = {'at':time.time()}
                try:
                    raw = subprocess.check_output(['kubectl','--context','open5gs-lab','get','--raw',
                        '/api/v1/nodes/open5gs-lab/proxy/stats/summary'],text=True,timeout=20)
                    row['pods'] = [p for p in json.loads(raw)['pods'] if p['podRef']['namespace']=='corepulse-monitoring']
                except (subprocess.SubprocessError, ValueError, KeyError) as exc:
                    row['error'] = str(exc)
                stream.write(json.dumps(row)+'\n')
                stream.flush()
                self.stop.wait(30)

    def finish(self):
        self.stop.set()
        for thread in self.threads:
            thread.join(timeout=50)
        save(self.directory/'probes.json', self.probes)
        save(self.directory/'monitoring-resource-usage.json', self.load)


def run_cli(args, cwd, name, accepted=(0,)):
    with (cwd/(name+'.stdout')).open('w') as stdout, (cwd/(name+'.stderr')).open('w') as stderr:
        # Existing CLI guards own their timeouts and rollback. A wrapper must
        # never SIGKILL a fault process merely to meet an estimate.
        result = subprocess.run(args, cwd=cwd, stdout=stdout, stderr=stderr)
    if result.returncode not in accepted:
        raise RuntimeError(f'{name} exited {result.returncode}; see {cwd/name}.stderr')


def reset_service(binary, directory, name):
    env = dict(os.environ, COREPULSE_BIN=binary)
    with (directory/(name+'-reset.log')).open('w') as log:
        result = subprocess.run(['bash', str(ROOT/'scripts/recover-service.sh')], cwd=ROOT, env=env,
                                stdout=log, stderr=subprocess.STDOUT)
    if result.returncode:
        raise RuntimeError('service reset failed; campaign stopped')


def doctor_ready(binary, directory, name, metric_wait=90):
    deadline = time.monotonic()+metric_wait
    attempt = 0
    while True:
        attempt += 1
        result = subprocess.run([binary,'doctor'],capture_output=True,text=True,timeout=90,cwd=directory)
        (directory/f'{name}-doctor-{attempt}.stdout').write_text(result.stdout)
        (directory/f'{name}-doctor-{attempt}.stderr').write_text(result.stderr)
        try:
            report = json.loads(result.stdout)
        except ValueError as exc:
            raise RuntimeError('doctor returned no valid report') from exc
        if result.returncode == 0 and report.get('ready'):
            return
        checks = {c['name']:c['status'] for c in report.get('checks',[])}
        # Fresh pods may not appear in Metrics API yet. Only that condition is
        # retried; packet, context, ownership, protocol and identity failures stop.
        warming = checks.get('resource_metrics') == 'fail' and all(
            checks.get(c) == 'pass' for c in ('ownership','context','workloads','packet_path','n2','n4'))
        warming = warming and checks.get('stable_pod_identities') in ('pass','skipped')
        if not warming or time.monotonic() >= deadline:
            raise RuntimeError(f'{name} doctor failed; see {directory}/{name}-doctor-{attempt}.stdout')
        time.sleep(5)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--binary', type=Path, required=True)
    parser.add_argument('--packet-loss-binary', type=Path)
    for kind in ('normal', 'amf', 'upf', 'packet-loss'):
        parser.add_argument('--'+kind, type=int, default=3)
    parser.add_argument('--prometheus', default='http://127.0.0.1:18790')
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--session-id', default='pilot-20261211')
    parser.add_argument('--interval', type=float, default=2)
    parser.add_argument('--normal-seconds', type=int, default=60)
    parser.add_argument('--pre-seconds', type=int, default=10)
    parser.add_argument('--post-seconds', type=int, default=30)
    parser.add_argument('--loss-percent', type=float, default=20)
    parser.add_argument('--loss-seconds', type=int, default=30)
    parser.add_argument('--apply', action='store_true')
    args = parser.parse_args()
    counts = {k: getattr(args, k.replace('-', '_')) for k in ('normal', 'amf', 'upf', 'packet-loss')}
    if any(n < 0 or n > 100 for n in counts.values()) or not sum(counts.values()) or not 1 <= args.interval <= 5 or args.normal_seconds < 30 or args.pre_seconds < 0 or args.post_seconds < 0:
        parser.error('invalid counts/durations; interval must be 1–5 seconds')
    if not math.isfinite(args.loss_percent) or not 0 < args.loss_percent <= 100 or not 1 <= args.loss_seconds <= 300:
        parser.error('loss must be finite and in (0,100]; loss duration must be 1–300 seconds')
    # This estimate includes observation and a declared reset allowance. It is
    # not a deadline: readiness failures stop the campaign rather than rush it.
    estimated = 180+counts['normal']*(args.normal_seconds+args.pre_seconds+args.post_seconds+180)
    estimated += (counts['amf']+counts['upf'])*(args.pre_seconds+120+args.post_seconds+180)
    estimated += counts['packet-loss']*(args.pre_seconds+args.loss_seconds+60+args.post_seconds+180)
    plan = {'counts': counts, 'estimated_seconds': estimated, 'reset_allowance_seconds': 180,
            'estimate_note': 'Nominal durations plus reset allowance; preflight/probes add time. No unsafe wall-clock kill.',
            'context': 'open5gs-lab', 'namespace': 'open5gs',
            'monitoring_namespace_never_targeted': 'corepulse-monitoring', 'interval_seconds': args.interval}
    plan['reset_policy'] = 'verified reset after every run; outside normal observation windows'
    print(json.dumps(plan), flush=True)
    if not args.apply:
        return
    output = args.output.resolve()
    if output == ROOT or ROOT in output.parents and not any((ROOT/name) in output.parents for name in ('reports', 'data')):
        parser.error('output must be ignored reports/data or outside the repository')
    binary = str(args.binary.resolve())
    packet = str((args.packet_loss_binary or args.binary).resolve())
    context = subprocess.check_output(['kubectl', 'config', 'current-context'], text=True).strip()
    if context != 'open5gs-lab':
        parser.error('requires open5gs-lab context')
    output.mkdir(parents=True, exist_ok=False)
    (output/'runs').mkdir()
    (output/'data').mkdir()
    plan.update(binary_sha256=digest(binary), packet_binary_sha256=digest(packet), session_id=args.session_id, started_at=time.time())
    plan['parameters'] = {k: str(v) if isinstance(v, Path) else v for k,v in vars(args).items()}
    plan['generator_sha256'] = {name:digest(ROOT/'scripts'/name) for name in ('campaign.py','campaign_data.py')}
    save(output/'campaign-manifest.json', plan)
    recorder = Recorder(Prometheus(args.prometheus), binary, output, args.interval)
    recorder.start()
    runs = []
    failure = None
    try:
        plan['initial_reset_started_at'] = time.time()
        save(output/'campaign-manifest.json', plan)
        reset_service(binary, output, 'campaign-initial')
        plan['initial_reset_finished_at'] = time.time()
        save(output/'campaign-manifest.json', plan)
        # A failed monitor is never acceptable as a pilot's starting condition.
        for _ in range(15):
            if recorder.rows and not recorder.rows[-1]['collector_missing'] and all(recorder.rows[-1]['source_up'].get(j, False) for j in ('corepulse-cadvisor', 'open5gs-amf', 'open5gs-smf', 'open5gs-upf')):
                break
            time.sleep(2)
        else:
            raise RuntimeError('monitoring unavailable before campaign')
        for kind, count in counts.items():
            for index in range(count):
                if recorder.error:
                    raise RuntimeError(recorder.error)
                name = f'{kind}-{index+1}'
                # Every run begins with the existing doctor gates, including N2/N4.
                doctor_ready(binary, output, name)
                run = {'run_id': str(uuid.uuid4()), 'session_id': args.session_id,
                       'fault_type': {'normal': 'normal', 'amf': 'pod_crash:amf', 'upf': 'pod_crash:upf', 'packet-loss': 'packet_loss:upf'}[kind],
                       'started_at': time.time(), 'quality': 'excluded', 'injected_at': None, 'removed_at': None, 'recovered_at': None}
                runs.append(run)
                with recorder.lock:
                    recorder.run_id = run['run_id']
                time.sleep(args.pre_seconds)
                # Existing verification probes have their own cost. Resource
                # freshness comes from the independent 2s Prometheus collector.
                command = [binary, 'baseline', '--runs', '1', '--samples', str(max(2, math.ceil(args.normal_seconds/10))), '--interval', '10s']
                if kind in ('amf', 'upf'):
                    command = [binary, 'pod-crash', '--target', kind, '--apply']
                elif kind == 'packet-loss':
                    command = [packet, 'packet-loss', '--target', 'upf', '--loss', str(args.loss_percent), '--duration', str(args.loss_seconds)+'s', '--apply']
                before = set((output/'runs').glob('*.json'))
                run_cli(command+['--runs-dir', str(output/'runs'), '--session-id', args.session_id], output, name, accepted=(0, 2))
                added = set((output/'runs').glob('*.json'))-before
                if len(added) != 1:
                    raise RuntimeError('exactly one source run record required')
                record_path = added.pop()
                record = json.loads(record_path.read_text())
                if record.get('quality') != 'clean':
                    raise RuntimeError('source run did not pass quality gates')
                run.update(source_run_id=record['run_id'], source_record=record_path.name, source_sha256=digest(record_path),
                           injected_at=timestamp(record.get('injected_at')), injection_requested_at=timestamp(record.get('injection_requested_at')),
                           removed_at=timestamp(record.get('fault_removed_at') or record.get('deployment_recovered_at')))
                if kind != 'normal' and run['injected_at'] is None:
                    raise RuntimeError('source run lacks a verified injection timestamp')
                if kind != 'normal':
                    # Reset only after the fault command releases ownership.
                    run['reset_started_at'] = time.time()
                    reset_service(binary, output, name)
                    run['recovered_at'] = run['reset_finished_at'] = time.time()
                time.sleep(args.post_seconds)
                run_cli([binary, 'verify-service'], output, name+'-post-probe')
                run.update(ended_at=time.time(), quality='clean')
                with recorder.lock:
                    recorder.run_id = None
                save(output/'campaign-runs.json', runs)
                print(json.dumps({'completed': name, 'seconds': run['ended_at']-run['started_at']}), flush=True)
                if kind == 'normal':
                    # The v3.2.6 lab can lose the radio link after 5–10 min and
                    # retain a stale gNB context. A declared reset between every
                    # run bounds that exposure; maintenance is outside normal
                    # intervals and never becomes normal training data.
                    run['reset_started_at'] = time.time()
                    reset_service(binary, output, name)
                    run['reset_finished_at'] = time.time()
                    save(output/'campaign-runs.json', runs)
    except BaseException as exc:
        failure = str(exc) or type(exc).__name__
        if runs and 'ended_at' not in runs[-1]:
            runs[-1]['ended_at'] = time.time()
        raise
    finally:
        recorder.finish()
        save(output/'campaign-runs.json', runs)
        complete = len(runs) == sum(counts.values()) and all(r['quality'] == 'clean' for r in runs)
        plan.update(ended_at=time.time(), status='failed' if failure or recorder.error or not complete else 'completed', error=failure or recorder.error,
                    observation_sha256=digest(output/'observations.jsonl'),
                    campaign_runs_sha256=digest(output/'campaign-runs.json'))
        save(output/'campaign-manifest.json', plan)
        good = [r for r in runs if r['quality'] == 'clean']
        rows, manifest = export(recorder.rows, good, output, step=args.interval)
        save(output/'feature-ablation.json', evaluate(rows, good))
        intervals = [b['at']-a['at'] for a, b in zip(recorder.rows, recorder.rows[1:])]
        freshness = {}
        for f in FEATURES:
            times = sorted({r['source_at'][f] for r in recorder.rows if f in r['source_at']})
            freshness[f] = quantiles([b-a for a, b in zip(times, times[1:])])
        summary = {'status': plan['status'], 'completed_runs': len(good), 'planned_runs': sum(counts.values()),
                   'duration_seconds': plan['ended_at']-plan['started_at'], 'observed_intervals': quantiles(intervals),
                   'source_intervals': freshness, 'points_per_window': quantiles([r['point_count'] for r in rows]),
                   'collector_missing_ratio': sum(r['collector_missing'] for r in recorder.rows)/max(1, len(recorder.rows)),
                   'feature_missing_ratios': {f: sum(f not in r['features'] for r in recorder.rows)/max(1,len(recorder.rows)) for f in FEATURES},
                   'phase_timeline': [{k: r[k] for k in ('run_id','window_start','window_end','phase','point_count','service_unknown_points')} for r in rows],
                   'dataset_sha256': manifest['csv_sha256'], 'error': plan['error']}
        try:
            disk = subprocess.check_output(['kubectl', '--context', 'open5gs-lab', '-n', 'corepulse-monitoring',
                'exec', 'deploy/corepulse-prometheus', '--', 'du', '-sk', '/prometheus'], text=True, timeout=20)
            summary['prometheus_disk_bytes'] = int(disk.split()[0])*1024
        except (subprocess.SubprocessError, ValueError, IndexError):
            summary['prometheus_disk_bytes'] = None
        save(output/'pilot-report.json', summary)


if __name__ == '__main__':
    main()
