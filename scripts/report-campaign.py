#!/usr/bin/env python3
"""Verify and summarize archived pilot evidence; no cluster/model calls."""
import argparse
from datetime import datetime, timezone
import hashlib
import json
from pathlib import Path

from campaign_data import FEATURES, evaluate, export, phase, quantiles


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def quantity(raw, cpu=False):
    if cpu:
        units = {'n': 1e-6, 'u': 1e-3, 'm': 1}
        return float(raw[:-1])*units[raw[-1]] if raw[-1] in units else float(raw)*1000
    for suffix, factor in (('Ki',1024),('Mi',1024**2),('Gi',1024**3),('K',1000),('M',1000**2),('G',1000**3)):
        if raw.endswith(suffix):
            return float(raw[:-len(suffix)])*factor
    return float(raw)


def analyze(directory, generator=None):
    directory = Path(directory)
    plan = json.loads((directory/'campaign-manifest.json').read_text())
    if plan.get('status') not in ('completed', 'failed'):
        raise ValueError('campaign is not finished')
    if sha(directory/'observations.jsonl') != plan['observation_sha256']:
        raise ValueError('observation hash mismatch')
    if plan.get('campaign_runs_sha256') and sha(directory/'campaign-runs.json') != plan['campaign_runs_sha256']:
        raise ValueError('campaign runs hash mismatch')
    if generator:
        for name, expected in plan.get('generator_sha256', {}).items():
            if name not in ('campaign.py', 'campaign_data.py') or sha(Path(generator)/name) != expected:
                raise ValueError('collector generator hash mismatch')
    all_runs = json.loads((directory/'campaign-runs.json').read_text())
    runs = [r for r in all_runs if r['quality'] == 'clean']
    for run in runs:
        if Path(run['source_record']).name != run['source_record'] or sha(directory/'runs'/run['source_record']) != run['source_sha256']:
            raise ValueError('source record hash mismatch')
    observations = [json.loads(line) for line in (directory/'observations.jsonl').read_text().splitlines()]
    rows, manifest = export(observations, runs, directory, step=plan['interval_seconds'],synthetic=plan.get('synthetic',False))
    manifest['exporter_sha256'] = sha(Path(__file__).with_name('campaign_data.py'))
    manifest['campaign_manifest_sha256'] = sha(directory/'campaign-manifest.json')
    manifest['excluded_run_ids'] = [r['run_id'] for r in all_runs if r['quality'] != 'clean']
    manifest['run_membership_hash_verified'] = 'campaign_runs_sha256' in plan
    manifest['protocol_hashes'] = {name:sha(directory/name) for name in ('label-protocol.json','environment.json') if (directory/name).exists()}
    if generator:
        manifest['collector_generator_sha256'] = {name:sha(Path(generator)/name) for name in ('campaign.py','campaign_data.py')}
    (directory/'dataset-manifest.json').write_text(json.dumps(manifest,indent=2)+'\n')
    ablation = evaluate(rows, runs)
    (directory/'feature-ablation.json').write_text(json.dumps(ablation,indent=2)+'\n')
    resources = {}
    seen = set()
    for read in json.loads((directory/'monitoring-resource-usage.json').read_text()):
        for pod in read['metrics_api'].get('items', []):
            name = pod['metadata']['name']
            family = 'cadvisor' if name.startswith('corepulse-cadvisor-') else 'prometheus' if name.startswith('corepulse-prometheus-') else None
            if family is None:
                continue
            key = (name, pod['timestamp'], pod['window'])
            if key in seen:
                continue
            seen.add(key)
            group = resources.setdefault(family, {'cpu_millicores': [], 'memory_bytes': [], 'source_windows': set()})
            group['cpu_millicores'].append(sum(quantity(c['usage']['cpu'],True) for c in pod['containers']))
            group['memory_bytes'].append(sum(quantity(c['usage']['memory']) for c in pod['containers']))
            group['source_windows'].add(pod['window'])
    usage = {name: {'cpu_millicores':quantiles(r['cpu_millicores']), 'memory_bytes':quantiles(r['memory_bytes']),
                    'source_windows':sorted(r['source_windows'])} for name,r in resources.items()}
    disk = []
    disk_path = directory/'monitoring-disk.jsonl'
    if disk_path.exists():
        for line in disk_path.read_text().splitlines():
            read = json.loads(line)
            for pod in read.get('pods', []):
                containers = pod.get('containers',[])
                roots = [c['rootfs']['usedBytes'] for c in containers if c.get('rootfs',{}).get('usedBytes') is not None]
                logs = [c['logs']['usedBytes'] for c in containers if c.get('logs',{}).get('usedBytes') is not None]
                disk.append({'at':read['at'], 'pod':pod['podRef']['name'],
                             'ephemeral_bytes':pod.get('ephemeral-storage',{}).get('usedBytes'),
                             'rootfs_bytes':sum(roots) if len(roots)==len(containers) and roots else None,
                             'log_bytes':sum(logs) if len(logs)==len(containers) and logs else None})
    intervals = quantiles([b['at']-a['at'] for a,b in zip(observations,observations[1:])])
    cadence = {}
    for feature in FEATURES:
        times = sorted({row['source_at'][feature] for row in observations if feature in row['source_at']})
        cadence[feature] = quantiles([b-a for a,b in zip(times,times[1:])])
    collection_report = directory/'pilot-collection-report.json'
    if not collection_report.exists():
        collection_report.write_bytes((directory/'pilot-report.json').read_bytes())
    original = json.loads(collection_report.read_text())
    report = {'status':plan['status'], 'completed_runs':len(runs), 'planned_runs':sum(plan['counts'].values()),
              'duration_seconds':plan['ended_at']-plan['started_at'], 'estimated_seconds':plan['estimated_seconds'],
              'observed_intervals_seconds':intervals, 'source_intervals_seconds':cadence,
              'collector_missing_ratio':sum(r['collector_missing'] for r in observations)/max(1,len(observations)),
              'full_window_points':quantiles([r['point_count'] for r in rows if r['window_end']-r['window_start'] >= 29]),
              'full_window_distinct_source_points':{f:quantiles([r[f+'_source_point_count'] for r in rows if r['window_end']-r['window_start'] >= 29]) for f in FEATURES},
              'all_window_points':quantiles([r['point_count'] for r in rows]),
              'feature_missing_ratios':{f:sum(f not in r['features'] for r in observations)/max(1,len(observations)) for f in FEATURES},
              'monitoring_usage':usage, 'monitoring_disk':disk, 'prometheus_tsdb_bytes':original.get('prometheus_disk_bytes'),
              'dataset_hashes':{name:sha(directory/name) for name in ('samples.csv','windows.csv','dataset-manifest.json')},
              'phase_timeline':[{k:r[k] for k in ('run_id','window_start','window_end','phase','point_count','service_unknown_points')} for r in rows],
              'ablation':{k:{m:v[m] for m in ('precision','recall','f1','coverage','confusion')} for k,v in ablation.get('variants',{}).items()},
              'ablation_unavailable_reason':ablation.get('reason'),
              'excluded_control_timeline':[],
              'error':plan.get('error')}
    # Failed controls remain outside the dataset/evaluation. Still expose their
    # observed phase transitions so the blocked pilot has inspectable evidence.
    for run in all_runs:
        if run['quality'] == 'clean':
            continue
        segments = []
        for sample in observations:
            if sample.get('run_id') != run['run_id']:
                continue
            label, state = phase(run, sample['at'], sample.get('probe'))
            if not segments or (segments[-1]['phase'],segments[-1]['service_state']) != (label,state):
                segments.append({'phase':label,'service_state':state,'first_at':sample['at'],'last_at':sample['at'],'points':0})
            segments[-1]['last_at'] = sample['at']
            segments[-1]['points'] += 1
        report['excluded_control_timeline'].append({'run_id':run['run_id'],'segments':segments})
    if generator:
        source = Path(generator)
        report['generator_sha256'] = {name:sha(source/name) for name in ('campaign.py','campaign_data.py')}
    (directory/'pilot-analysis.json').write_text(json.dumps(report,indent=2)+'\n')
    (directory/'pilot-report.json').write_text(json.dumps(report,indent=2)+'\n')
    lines = ['# Phase-1 pilot evidence', '', f"Status: {report['status']}; {len(runs)}/{report['planned_runs']} completed runs.",
             f"Measured duration: {report['duration_seconds']/60:.2f} minutes; planned estimate: {report['estimated_seconds']/60:.2f} minutes.",
             '', '## Sampling', '', f"Capture interval median/p95: {intervals['median']} / {intervals['p95']} seconds.",
             f"Collector-missing attempts: {report['collector_missing_ratio']:.2%}.",
             f"Full-window points median/p95: {report['full_window_points']['median']} / {report['full_window_points']['p95']}.",
             '', '| Feature | Source interval median (s) | p95 (s) | Missing |', '| --- | ---: | ---: | ---: |']
    for f in FEATURES:
        lines.append(f"| {f} | {cadence[f]['median']} | {cadence[f]['p95']} | {report['feature_missing_ratios'][f]:.2%} |")
    lines += ['', '## Monitoring load', '', 'CPU values are millicores from distinct Metrics API source frames; they are interval averages, not 2s instantaneous peaks.',
              '', '| Component | CPU median / p95 (m) | RAM median / p95 (MiB) |', '| --- | ---: | ---: |']
    for name, r in usage.items():
        lines.append(f"| {name} | {r['cpu_millicores']['median']:.2f} / {r['cpu_millicores']['p95']:.2f} | {r['memory_bytes']['median']/1024**2:.2f} / {r['memory_bytes']['p95']/1024**2:.2f} |")
    lines += ['', f"Prometheus TSDB usage at completion: {report['prometheus_tsdb_bytes']} bytes.",
              'Per-pod rootfs/log/ephemeral storage snapshots and their actual observation timestamps are retained in pilot-analysis.json. Disk observation began after the pilot started; no zero starting usage is assumed.',
              '', '## Example phase timeline', '', '| UTC start | UTC end | Phase | Points | Unknown-service points |', '| --- | --- | --- | ---: | ---: |']
    example = next((r['run_id'] for r in runs if r['fault_type']=='pod_crash:upf'), runs[0]['run_id'] if runs else None)
    for r in rows:
        if r['run_id']==example:
            start=datetime.fromtimestamp(r['window_start'],timezone.utc).isoformat()
            end=datetime.fromtimestamp(r['window_end'],timezone.utc).isoformat()
            lines.append(f"| {start} | {end} | {r['phase']} | {r['point_count']} | {r['service_unknown_points']} |")
    lines += ['', '## Paired fixed-reference check', '', '| Variant | Precision | Recall | F1 | Coverage |', '| --- | ---: | ---: | ---: | ---: |']
    for k,v in report['ablation'].items():
        lines.append(f"| {k} | {v['precision']:.4f} | {v['recall']:.4f} | {v['f1']:.4f} | {v['coverage']:.4f} |")
    if not report['ablation']:
        lines += ['', 'Unavailable: '+str(report['ablation_unavailable_reason'])+'. No performance score is inferred from excluded controls.']
    if report['excluded_control_timeline']:
        lines += ['', '## Excluded control evidence', '', 'These transitions are diagnostic only; they are absent from the accepted CSV cohort.', '',
                  '| UTC first observation | UTC last observation | Phase | Service | Points |', '| --- | --- | --- | --- | ---: |']
        for run in report['excluded_control_timeline']:
            for s in run['segments']:
                first=datetime.fromtimestamp(s['first_at'],timezone.utc).isoformat()
                last=datetime.fromtimestamp(s['last_at'],timezone.utc).isoformat()
                lines.append(f"| {first} | {last} | {s['phase']} | {s['service_state']} | {s['points']} |")
    lines += ['', 'These are a small, single-session z-score plumbing check, not neural-model scores or independent generalization evidence. No larger campaign was started.']
    (directory/'pilot-report.md').write_text('\n'.join(lines)+'\n')
    return report


if __name__ == '__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('directory',type=Path)
    parser.add_argument('--generator',type=Path)
    args=parser.parse_args()
    report=analyze(args.directory,args.generator)
    print(json.dumps({k:report[k] for k in ('status','completed_runs','duration_seconds','collector_missing_ratio')}))
