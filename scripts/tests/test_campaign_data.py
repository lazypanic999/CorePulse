"""Synthetic campaign labels/rates/ablation; no Kubernetes commands."""
import importlib.util
import json
import math
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock
from types import SimpleNamespace

SCRIPTS = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SCRIPTS))
import campaign_data as data
from campaign import Prometheus, doctor_ready


class RateTests(unittest.TestCase):
    def test_rate_uses_source_time_and_reset_is_missing(self):
        self.assertEqual(data.rate((10, 1), (14, 3)), (2, False))
        self.assertEqual(data.rate((14, 3), (2, 5)), (None, True))
        self.assertEqual(data.rate((10, 1), (10, 3)), (0, False))
        self.assertEqual(data.rate((10, 1), (14, 1)), (None, False))
        self.assertEqual(data.rate(None, (14, 1)), (None, False))

    def test_invalid_counter_rejected(self):
        for current in ((-1, 1), (math.nan, 1), (1, math.inf)):
            with self.assertRaises(ValueError):
                data.rate(None, current)
        with self.assertRaises(ValueError):
            data.rate((0,0),(1e308,1e-10))

    def test_counter_outage_reset_and_stale_data(self):
        features = data.Features()
        tags = {'metric': 'fivegs_amffunction_rm_reginitreq', 'job': 'open5gs-amf'}
        def extract(value, at, observed=None, up=True):
            return features.extract([{'labels': tags, 'value': value, 'source_at': at}],
                                    at if observed is None else observed, {'open5gs-amf': up})[0]
        self.assertNotIn('amf_registration_requests_rate', extract(10, 1))
        self.assertEqual(extract(14, 3)['amf_registration_requests_rate'], 2)
        self.assertNotIn('amf_registration_requests_rate', extract(20, 3))
        self.assertNotIn('amf_registration_requests_rate', extract(20, 5, observed=20))
        self.assertEqual(extract(2, 5)['counter_reset_count'], 1)
        self.assertNotIn('amf_registration_requests_rate', extract(20, 20))
        self.assertNotIn('counter_reset_count', extract(25, 22, up=False))

    def test_infrastructure_and_other_namespace_are_never_features(self):
        for namespace, pod in [('corepulse-monitoring', 'corepulse-cadvisor-x'), ('production', 'open5gs-amf-x')]:
            values, _ = data.Features().extract([{'labels': {'metric': 'container_memory_working_set_bytes',
                'job': 'corepulse-cadvisor', 'namespace': namespace, 'pod': pod, 'container': 'amf'},
                'value': 123, 'source_at': 1}], 1, {'corepulse-cadvisor': True})
            self.assertNotIn('amf_memory_bytes', values)
            self.assertNotIn('observed_pod_count', values)


class LabelTests(unittest.TestCase):
    def setUp(self):
        self.run = {'fault_type': 'pod_crash:amf', 'injected_at': 10, 'removed_at': 20, 'recovered_at': 30}

    def test_all_six_phases_and_boundaries(self):
        for at, wanted in ((9, 'pre_injection'), (10, 'injection_active'), (20, 'recovering'), (30, 'recovered')):
            self.assertEqual(data.phase(self.run, at, {'at': at, 'status': 'healthy'})[0], wanted)
        self.assertEqual(data.phase({'fault_type': 'normal'}, 1, None)[0], 'normal')
        self.assertEqual(data.phase(self.run, 11, {'at': 11, 'status': 'degraded'})[0], 'service_degraded')

    def test_injection_never_invents_degradation(self):
        self.assertEqual(data.phase(self.run, 11, None), ('injection_active', 'unknown'))
        self.assertEqual(data.phase(self.run, 15, {'at': 1, 'status': 'degraded'}), ('injection_active', 'unknown'))
        self.assertEqual(data.phase(self.run, 15, {'at': 16, 'status': 'degraded'}), ('injection_active', 'unknown'))
        self.assertEqual(data.phase(self.run, 31, None), ('recovering', 'unknown'))

    def test_probe_completion_is_causal_and_not_refreshed_by_a_run_boundary(self):
        probe = {'at':1, 'completed_at':10, 'status':'degraded'}
        self.assertEqual(data.phase(self.run,9,probe)[1], 'unknown')
        self.assertEqual(data.phase(self.run,10,probe)[0], 'service_degraded')
        self.assertEqual(data.phase(self.run,17,probe)[1], 'unknown')
        run = dict(self.run,run_id='invented',session_id='fixture',started_at=20,ended_at=24,quality='clean')
        observations = [{'run_id':None,'at':2,'features':{},'probe':{'at':1,'status':'healthy'}},
                        {'run_id':'invented','at':20,'features':{},'probe':{'at':1,'status':'healthy'}}]
        with tempfile.TemporaryDirectory() as directory:
            rows,_=data.export(observations,[run],directory)
            self.assertEqual(rows[0]['service_unknown_points'],1)

    def test_export_splits_at_phase_boundaries_and_hashes_csv(self):
        run = dict(self.run, run_id='invented', session_id='fixture', started_at=0, ended_at=40, quality='clean')
        observations = [{'run_id': 'invented', 'at': at, 'features': {'amf_cpu_cores': 0},
                         'probe': {'at': at, 'status': 'degraded' if at == 12 else 'healthy'}} for at in range(0,40,2)]
        with tempfile.TemporaryDirectory() as directory:
            rows, manifest = data.export(observations, [run], directory)
            self.assertIn('service_degraded', [r['phase'] for r in rows])
            self.assertTrue(all(r['window_start'] < r['window_end'] for r in rows))
            self.assertEqual(sum(r['point_count'] for r in rows), 20)
            self.assertTrue(all(r['amf_cpu_cores'] == 0 for r in rows))
            self.assertTrue(all(r['upf_cpu_cores'] == '' for r in rows))
            saved = json.loads((Path(directory)/'dataset-manifest.json').read_text())
            self.assertEqual(saved['csv_sha256'], manifest['csv_sha256'])
            self.assertFalse(saved['missingness_is_model_input'])

    def test_packet_recovery_uses_distinct_completed_probes_before_cleanup(self):
        run=dict(self.run,run_id='fixture',session_id='synthetic',started_at=0,ended_at=50,recovered_at=40,quality='clean')
        observations=[{'at':at,'run_id':'fixture','features':{'amf_cpu_cores':0},
                       'probe':{'at':at,'completed_at':at,'status':'healthy'}} for at in (22,24,26)]
        with tempfile.TemporaryDirectory() as directory:
            rows,manifest=data.export(observations,[run],directory,synthetic=True)
            self.assertEqual(manifest['runs'][0]['service_recovered_at'],24)
            self.assertEqual(manifest['runs'][0]['maintenance_verified_at'],40)
            self.assertEqual(rows[-1]['phase'],'recovered')


class AblationTests(unittest.TestCase):
    def test_known_confusion_counts_and_no_heldout_preprocessing_leakage(self):
        runs = [{'run_id':f'n{i}','fault_type':'normal','quality':'clean'} for i in range(3)]
        runs.append({'run_id':'fault','fault_type':'pod_crash:upf','quality':'clean'})
        rows = [{'run_id':r['run_id'],'fault_type':r['fault_type'],'phase':'normal' if r['fault_type']=='normal' else 'injection_active',
                 'window_start':0,**dict.fromkeys(data.FEATURES,1)} for r in runs]
        rows[2]['amf_cpu_cores']=100  # deliberately false alarm on held-out normal
        rows[3]['amf_registered_ue']=0  # only a flagged feature identifies this fault
        report=data.evaluate(rows,runs)
        with_leak=report['variants']['with_leakage']
        without=report['variants']['without_leakage']
        self.assertEqual(with_leak['confusion'],{'tp':1,'fp':1,'fn':0,'tn':0})
        self.assertAlmostEqual(with_leak['f1'],2/3)
        self.assertEqual(without['confusion'],{'tp':0,'fp':1,'fn':1,'tn':0})
        self.assertEqual(without['f1'],0)
        rows[3]['amf_cpu_cores']=999999
        changed=data.evaluate(rows,runs)
        self.assertEqual(with_leak['training_parameters'],changed['variants']['with_leakage']['training_parameters'])

    def test_variants_have_identical_heldout_rows_and_training_only_fit(self):
        runs = [{'run_id': f'n{i}', 'fault_type': 'normal', 'quality': 'clean'} for i in range(3)]
        runs.append({'run_id': 'f', 'fault_type': 'pod_crash:amf', 'quality': 'clean'})
        rows = [{'run_id': r['run_id'], 'fault_type': r['fault_type'], 'phase': 'normal' if r['fault_type']=='normal' else 'injection_active',
                 'window_start': 0, **dict.fromkeys(data.FEATURES, 1)} for r in runs]
        rows[-1]['amf_cpu_cores'] = 100
        rows[-1]['collector_missing_points'] = 1
        report = data.evaluate(rows, runs)
        a, b = report['variants'].values()
        self.assertEqual([p['run_id'] for p in a['predictions']], [p['run_id'] for p in b['predictions']])
        self.assertFalse(set(b['features']) & data.LEAKAGE)
        self.assertEqual(a['coverage'], .5)
        self.assertIsNone(a['predictions'][-1]['predicted'])
        self.assertEqual(a['confusion']['fn'],1)
        self.assertEqual(a['abstained']['fault'],1)
        self.assertEqual(report['train_run_ids'], ['n0','n1'])


class FreshnessTests(unittest.TestCase):
    def test_rls_peer_patch_is_idempotent_and_preserves_other_config(self):
        spec=importlib.util.spec_from_file_location('rls_peer',SCRIPTS/'configure-rls-headless.py')
        module=importlib.util.module_from_spec(spec);spec.loader.exec_module(module)
        config='gnbSearchList:\n  - gnb-service\n\nother: preserved\n'
        expected='gnbSearchList:\n  - corepulse-gnb-rls\n\nother: preserved\n'
        self.assertEqual(module.replace_peer(config),expected)
        self.assertEqual(module.replace_peer(expected),expected)
        with self.assertRaises(ValueError):
            module.replace_peer(config+'  - gnb-service\n')

    def test_only_missing_new_pod_metrics_can_retry_doctor(self):
        names=('ownership','context','workloads','packet_path','n2','n4','resource_metrics','stable_pod_identities')
        def response(failed=None):
            return SimpleNamespace(returncode=2 if failed else 0,stderr='',stdout=json.dumps({
                'ready':failed is None,'checks':[{'name':n,'status':'fail' if n==failed else 'pass'} for n in names]}))
        with tempfile.TemporaryDirectory() as directory:
            with mock.patch('campaign.subprocess.run',side_effect=[response('resource_metrics'),response()]) as run, mock.patch('campaign.time.sleep'):
                doctor_ready('invented-binary',Path(directory),'fixture')
                self.assertEqual(run.call_count,2)
            with mock.patch('campaign.subprocess.run',return_value=response('packet_path')) as run:
                with self.assertRaises(RuntimeError):
                    doctor_ready('invented-binary',Path(directory),'bad-packet')
                self.assertEqual(run.call_count,1)

    def test_metric_values_source_timestamps_and_up_share_one_query(self):
        p = Prometheus('http://127.0.0.1:18790')
        tags = {'metric':'container_cpu_usage_seconds_total','job':'corepulse-cadvisor','pod':'amf'}
        rows = [{'metric':dict(tags,observation='value'),'value':[20,'100']},
                {'metric':dict(tags,observation='source_at'),'value':[20,'19']},
                {'metric':{'job':'corepulse-cadvisor','metric':'up','observation':'up'},'value':[20,'1']}]
        with mock.patch.object(p,'query',return_value=rows) as query:
            samples,up=p.read()
        query.assert_called_once()
        self.assertEqual(samples[0]['value'],100)
        self.assertEqual(samples[0]['source_at'],19)
        self.assertTrue(up['corepulse-cadvisor'])

    def test_explicit_source_timestamp_including_pod_cgroups(self):
        spec = importlib.util.spec_from_file_location('freshness', SCRIPTS/'measure-metric-freshness.py')
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        raw = 'container_cpu_usage_seconds_total{namespace="open5gs",pod="amf",container="",id="/pod"} 1 2000\n'
        self.assertEqual(list(module.timestamps(raw).values()), [2])
        self.assertEqual(module.timestamps(raw.replace('open5gs','production')), {})
        self.assertEqual(module.summary([1,2,10])['p95_seconds'], 10)
