"""Versioned campaign CSV, causal counter rates, phase labels and feature ablation.

No cluster access. Metadata and probe evidence never become fitted features.
"""
import csv
import hashlib
import json
import math
from pathlib import Path
import statistics

PHASES = ('normal', 'pre_injection', 'injection_active', 'service_degraded', 'recovering', 'recovered')
COMPONENTS = ('amf', 'smf', 'upf', 'gnb', 'ue')
METRICS = {
    'fivegs_amffunction_rm_registeredsubnbr': ('amf_registered_ue', 'gauge', True),
    'fivegs_amffunction_rm_reginitreq': ('amf_registration_requests_rate', 'counter', False),
    'fivegs_amffunction_rm_reginitsucc': ('amf_registration_successes_rate', 'counter', False),
    'fivegs_amffunction_rm_reginitfail': ('amf_registration_failures_rate', 'counter', False),
    'fivegs_smffunction_sm_sessionnbr': ('smf_active_sessions', 'gauge', True),
    'fivegs_smffunction_sm_pdusessioncreationreq': ('smf_pdu_requests_rate', 'counter', False),
    'fivegs_smffunction_sm_pdusessioncreationsucc': ('smf_pdu_successes_rate', 'counter', False),
    'fivegs_smffunction_sm_pdusessioncreationfail': ('smf_pdu_failures_rate', 'counter', False),
    'fivegs_ep_n3_gtp_indatapktn3upf': ('upf_n3_rx_packets_rate', 'counter', False),
    'fivegs_ep_n3_gtp_outdatapktn3upf': ('upf_n3_tx_packets_rate', 'counter', False),
    'fivegs_upffunction_sm_n4sessionestabreq': ('upf_n4_requests_rate', 'counter', False),
}
FEATURES = tuple(f'{c}_{s}' for c in COMPONENTS for s in ('cpu_cores', 'memory_bytes')) + tuple(v[0] for v in METRICS.values()) + ('observed_pod_count', 'counter_reset_count', 'registered_ue_drop')
LEAKAGE = {'amf_registered_ue', 'smf_active_sessions', 'observed_pod_count', 'counter_reset_count', 'registered_ue_drop'}
# Resource/protocol availability can identify a deleted pod too. Missingness is
# diagnostic metadata; neither variant may fit availability/masks or timestamps.


def quantiles(values):
    values = sorted(values)
    return {'count': len(values), 'median': statistics.median(values) if values else None,
            'p95': values[max(0, math.ceil(.95*len(values))-1)] if values else None}


def rate(previous, current):
    """Return (rate, reset). A reset/unknown interval is missing, never a spike."""
    value, now = current
    if not all(math.isfinite(v) for v in current) or value < 0:
        raise ValueError('invalid counter observation')
    if previous is None:
        return None, False
    before, at = previous
    if not all(math.isfinite(v) for v in (before, at, value, now)) or before < 0 or value < 0:
        raise ValueError('invalid counter observation')
    if now <= at:
        return None, False
    if value < before:
        return None, True
    result=(value-before)/(now-at)
    if not math.isfinite(result):
        raise ValueError('counter rate overflow')
    return result, False


def component(tags):
    pod = tags.get('pod', '')
    for c in COMPONENTS:
        if pod.startswith('open5gs-'+c+'-') or pod.startswith('ueransim-'+c+'-'):
            return c
    return None


class Features:
    def __init__(self, max_age=5):
        self.previous = {}
        self.max_age = max_age
        self.previous_registered = None

    def extract(self, samples, observed_at, source_up):
        values, resets, groups, pods, times = {}, 0, {}, set(), {}
        for item in samples:
            tags, value, stamp = item['labels'], item['value'], item['source_at']
            metric, job = tags['metric'], tags.get('job', '')
            if not source_up.get(job, False) or stamp > observed_at + 1 or observed_at-stamp > self.max_age:
                continue
            if not math.isfinite(value) or not math.isfinite(stamp) or value < 0:
                raise ValueError('invalid metric observation')
            identity = tuple(sorted(tags.items()))
            previous = self.previous.get(identity)
            if previous is not None and stamp < previous[1]:
                continue
            name, kind = None, None
            if metric.startswith('container_'):
                c = component(tags)
                if tags.get('namespace') != 'open5gs' or not c or tags.get('container') in ('', 'POD', None):
                    continue
                pods.add(tags['pod'])
                if metric == 'container_cpu_usage_seconds_total':
                    name, kind = c+'_cpu_cores', 'counter'
                elif metric == 'container_memory_working_set_bytes':
                    name, kind = c+'_memory_bytes', 'gauge'
            elif metric in METRICS:
                name, kind, _ = METRICS[metric]
            if name is None:
                continue
            result = value
            if kind == 'counter':
                result, reset = rate(previous, (value, stamp))
                resets += reset
                if previous is not None and stamp-previous[1] > self.max_age:
                    result = None
            # Keep the last distinct source timestamp, including on reset.
            if previous is None or stamp > previous[1]:
                self.previous[identity] = (value, stamp)
            if result is not None:
                groups.setdefault(name, []).append(result)
                times[name] = max(times.get(name, 0), stamp)
        values.update({name: sum(parts) for name, parts in groups.items()})
        if not all(math.isfinite(v) for v in values.values()):
            raise ValueError('feature aggregation overflow')
        # Collector outages must not manufacture a pod-count drop or reset=0.
        if source_up.get('corepulse-cadvisor', False) and pods:
            values['observed_pod_count'] = len(pods)
        if samples and any(source_up.values()):
            values['counter_reset_count'] = resets
        registered = values.get('amf_registered_ue')
        if registered is not None:
            if self.previous_registered is not None:
                values['registered_ue_drop'] = float(registered < self.previous_registered)
            self.previous_registered = registered
        return values, times


def phase(run, at, probe, probe_ttl=6):
    """Probe degradation overrides lifecycle phase without hiding injection state."""
    observed = probe.get('completed_at', probe.get('available_at', probe['at'])) if probe else None
    fresh = probe is not None and probe['at'] <= observed <= at and at-observed <= probe_ttl and probe.get('status') in ('healthy', 'degraded')
    if fresh and probe['status'] == 'degraded':
        return 'service_degraded', 'degraded'
    state = 'healthy' if fresh else 'unknown'
    if run['fault_type'] == 'normal':
        return 'normal', state
    injected, removed = run.get('injected_at'), run.get('removed_at')
    if injected is None or at < injected:
        return 'pre_injection', state
    recovered = run.get('recovered_at')
    if recovered is not None and at >= recovered and fresh:
        return 'recovered', state
    if removed is None or at < removed:
        return 'injection_active', state
    return 'recovering', state


def export(observations, runs, directory, window=30, step=2, synthetic=False):
    directory = Path(directory)
    directory.mkdir(parents=True, exist_ok=True)
    if window <= 0 or step <= 0:
        raise ValueError('window and step must be positive')
    if not isinstance(synthetic,bool):
        raise ValueError('synthetic declaration must be boolean')
    # Legacy CLI CheckedAt is the beginning of a possibly multi-second probe.
    # Its result is causal only once available. Older collectors did not record
    # completion: first appearance in the append-only capture is a conservative
    # upper bound, shared across runs rather than refreshed at every boundary.
    prepared, available = [], {}
    for raw in sorted(observations, key=lambda s:s['at']):
        sample = dict(raw)
        if raw.get('probe'):
            probe = dict(raw['probe'])
            key = (probe['at'], probe['status'], probe.get('sent'), probe.get('received'))
            probe['available_at'] = available.setdefault(key, raw['at'])
            sample['probe'] = probe
        prepared.append(sample)
    rows = []
    sequence_rows = []
    labeled_runs = []
    for original_run in runs:
        run = dict(original_run)
        run['maintenance_verified_at'] = run.get('recovered_at')
        samples = [s for s in prepared if s['run_id'] == run['run_id']]
        # Packet recovery can precede the deliberate cleanup reset. Use two
        # distinct completed post-removal probes, never two cached sample rows.
        seen_probes, streak = set(), 0
        if run.get('removed_at') is not None:
            for s in samples:
                probe = s.get('probe')
                if not probe or probe['at'] < run['removed_at']:
                    continue
                identity = (probe['at'],probe['status'])
                if identity in seen_probes:
                    continue
                seen_probes.add(identity)
                completed = probe.get('completed_at',probe.get('available_at',probe['at']))
                if completed > s['at']:
                    continue
                streak = streak+1 if probe['status']=='healthy' else 0
                if streak==2:
                    run['recovered_at'] = run['service_recovered_at'] = completed
                    break
        labeled_runs.append(run)
        if len({s['at'] for s in samples}) != len(samples):
            raise ValueError('duplicate observation timestamp')
        for s in samples:
            if not run['started_at'] <= s['at'] < run['ended_at']:
                raise ValueError('observation outside run')
            label, service = phase(run, s['at'], s.get('probe'))
            point = {'run_id': run['run_id'], 'session_id': run['session_id'], 'fault_type': run['fault_type'],
                     'observed_at': s['at'], 'phase': label, 'service_state': service,
                     'collector_missing': s.get('collector_missing', False)}
            point['maintenance_active'] = run.get('reset_started_at') is not None and s['at'] >= run['reset_started_at'] and (run.get('reset_finished_at') is None or s['at'] < run['reset_finished_at'])
            probe = s.get('probe') or {}
            point.update(probe_started_at=probe.get('at',''), probe_available_at=probe.get('completed_at',probe.get('available_at','')),
                         probe_status=probe.get('status','unknown'),probe_sent=probe.get('sent',''),probe_received=probe.get('received',''))
            for f in FEATURES:
                value = s['features'].get(f)
                if value is not None and (not math.isfinite(value) or value < 0):
                    raise ValueError('invalid feature value')
                point[f] = '' if value is None else value
                point[f+'_source_at'] = s.get('source_at', {}).get(f, '')
            sequence_rows.append(point)
        # One phase per row: split windows at observed phase transitions. Never
        # vote a short degraded interval away inside a long healthy window.
        bucket, boundary, last_phase = [], run['started_at'], None
        def flush(end):
            if not bucket:
                return
            phases = {phase(run, s['at'], s.get('probe'))[0] for s in bucket}
            if len(phases) != 1:
                raise ValueError('mixed phase window')
            row = {'run_id': run['run_id'], 'session_id': run['session_id'], 'fault_type': run['fault_type'],
                   'window_start': boundary, 'window_end': end, 'phase': next(iter(phases)),
                   'point_count': len(bucket), 'expected_points': max(1, math.ceil((end-boundary)/step)),
                   'collector_missing_points': sum(s.get('collector_missing', False) for s in bucket),
                   'maintenance_active_points': sum(run.get('reset_started_at') is not None and s['at'] >= run['reset_started_at'] and (run.get('reset_finished_at') is None or s['at'] < run['reset_finished_at']) for s in bucket),
                   'service_unknown_points': sum(phase(run, s['at'], s.get('probe'))[1] == 'unknown' for s in bucket),
                   'injection_active_points': sum(run.get('injected_at') is not None and s['at'] >= run['injected_at'] and (run.get('removed_at') is None or s['at'] < run['removed_at']) for s in bucket)}
            for f in FEATURES:
                observed = [s['features'][f] for s in bucket if f in s['features']]
                row[f] = statistics.mean(observed) if observed else ''
                row[f+'_missing_ratio'] = 1-len(observed)/len(bucket)
                row[f+'_source_point_count'] = len({s.get('source_at',{}).get(f) for s in bucket
                                                   if f in s['features'] and f in s.get('source_at',{})})
            rows.append(row)
        for s in samples:
            label = phase(run, s['at'], s.get('probe'))[0]
            if bucket and (s['at'] >= boundary+window or label != last_phase):
                flush(s['at'])
                bucket, boundary = [], s['at']
            bucket.append(s)
            last_phase = label
        flush(run['ended_at'])
    columns = ['run_id', 'session_id', 'fault_type', 'window_start', 'window_end', 'phase', 'point_count', 'expected_points', 'collector_missing_points', 'maintenance_active_points', 'service_unknown_points', 'injection_active_points']
    columns += [name for f in FEATURES for name in (f, f+'_missing_ratio', f+'_source_point_count')]
    path = directory/'windows.csv'
    with path.open('w', newline='') as stream:
        writer = csv.DictWriter(stream, fieldnames=columns)
        writer.writeheader()
        writer.writerows(rows)
    samples_path = directory/'samples.csv'
    sample_columns = ['run_id', 'session_id', 'fault_type', 'observed_at', 'phase', 'service_state', 'collector_missing', 'maintenance_active',
                      'probe_started_at','probe_available_at','probe_status','probe_sent','probe_received']
    sample_columns += [name for f in FEATURES for name in (f, f+'_source_at')]
    with samples_path.open('w', newline='') as stream:
        writer = csv.DictWriter(stream, fieldnames=sample_columns)
        writer.writeheader()
        writer.writerows(sequence_rows)
    manifest = {'schema_version': 1, 'kind': 'campaign_windows', 'window_seconds': window, 'step_seconds': step,
                'csv_sha256': hashlib.sha256(path.read_bytes()).hexdigest(), 'phases': PHASES,
                'samples_csv_sha256': hashlib.sha256(samples_path.read_bytes()).hexdigest(),
                'features': FEATURES, 'leakage_features': sorted(LEAKAGE), 'missingness_is_model_input': False,
                'runs': labeled_runs, 'windows': len(rows), 'synthetic': synthetic}
    (directory/'dataset-manifest.json').write_text(json.dumps(manifest, indent=2)+'\n')
    return rows, manifest


def evaluate(rows, runs):
    """Phase-1 plumbing check with a predeclared normal-only z-score reference.

    This does not implement/select a Phase-2 model. Final normal run is held out,
    all fault runs held out; both variants use exactly the same rows/identities.
    """
    normals = [r['run_id'] for r in runs if r['fault_type'] == 'normal' and r['quality'] == 'clean']
    if len(normals) < 3:
        return {'available': False, 'reason': 'at least three clean normal runs required'}
    train_ids, test_ids = normals[:-1], [r['run_id'] for r in runs if r['run_id'] not in normals[:-1] and r['quality'] == 'clean']
    train = [r for r in rows if r['run_id'] in train_ids and r['phase'] == 'normal']
    test = [r for r in rows if r['run_id'] in test_ids and r['phase'] not in ('pre_injection', 'recovered') and not r.get('maintenance_active_points',0)]
    if len(train) < 2 or not test:
        return {'available': False, 'reason': 'training/test windows are empty or insufficient'}
    report = {'available': True, 'train_run_ids': train_ids, 'test_run_ids': test_ids, 'threshold': 3,
              'target': 'normal versus injected-fault scenario; not packet-health truth',
              'note': 'Small single-session pilot; not a generalization or neural performance claim.', 'variants': {}}
    report['excluded_windows'] = {'maintenance':sum(bool(r.get('maintenance_active_points',0)) for r in rows if r['run_id'] in test_ids),
                                  'pre_injection_or_recovered':sum(r['phase'] in ('pre_injection','recovered') for r in rows if r['run_id'] in test_ids)}
    for variant, chosen in [('with_leakage', FEATURES), ('without_leakage', tuple(f for f in FEATURES if f not in LEAKAGE))]:
        fitted = {}
        for f in chosen:
            values = [float(r[f]) for r in train if r[f] != '']
            if values:
                median = statistics.median(values)
                filled = [float(r[f]) if r[f] != '' else median for r in train]
                mean = statistics.mean(filled)
                fitted[f] = (median, mean, max(statistics.pstdev(filled), .05*max(abs(mean), 1)))
        predictions = []
        for r in test:
            if r.get('collector_missing_points', 0) or not fitted:
                predictions.append({'run_id': r['run_id'], 'window_start': r['window_start'], 'fault_type': r['fault_type'],
                                    'truth': r['fault_type'] != 'normal', 'predicted': None, 'score': None, 'reason': 'collector missing or no fitted features'})
                continue
            score = max((abs((float(r[f]) if r[f] != '' else median)-mean)/scale for f, (median, mean, scale) in fitted.items()), default=0)
            predictions.append({'run_id': r['run_id'], 'window_start': r['window_start'], 'fault_type': r['fault_type'],
                                'truth': r['fault_type'] != 'normal', 'predicted': score > 3, 'score': score})
        scored = [p for p in predictions if p['predicted'] is not None]
        tp = sum(p['truth'] and p['predicted'] for p in scored)
        fp = sum(not p['truth'] and p['predicted'] for p in scored)
        # Unavailable fault windows remain missed recall, matching the existing
        # Go evaluation contract. Missing normal windows are not false alarms.
        fn = sum(p['truth'] and p['predicted'] is not True for p in predictions)
        tn = sum(not p['truth'] and p['predicted'] is False for p in predictions)
        precision, recall = tp/(tp+fp) if tp+fp else 0, tp/(tp+fn) if tp+fn else 0
        report['variants'][variant] = {'features': list(fitted), 'dropped_all_missing': [f for f in chosen if f not in fitted],
                                      'training_parameters': {f:{'median':p[0],'mean':p[1],'scale':p[2]} for f,p in fitted.items()},
                                      'precision': precision, 'recall': recall, 'f1': 2*precision*recall/(precision+recall) if precision+recall else 0,
                                      'coverage': len(scored)/len(predictions) if predictions else 0,
                                      'abstained': {'normal':sum(not p['truth'] and p['predicted'] is None for p in predictions),
                                                    'fault':sum(p['truth'] and p['predicted'] is None for p in predictions)},
                                      'confusion': {'tp': tp, 'fp': fp, 'fn': fn, 'tn': tn}, 'predictions': predictions}
    return report
