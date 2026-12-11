"""Archived report verification and Kubernetes quantity units; no live source."""
import hashlib
import importlib.util
import json
from pathlib import Path
import sys
import tempfile
import unittest

SCRIPTS=Path(__file__).resolve().parents[1]
sys.path.insert(0,str(SCRIPTS))
spec=importlib.util.spec_from_file_location('campaign_report',SCRIPTS/'report-campaign.py')
report=importlib.util.module_from_spec(spec);spec.loader.exec_module(report)


class ReportTests(unittest.TestCase):
    def test_quantity_units(self):
        self.assertAlmostEqual(report.quantity('1000000n',True),1)
        self.assertEqual(report.quantity('25m',True),25)
        self.assertEqual(report.quantity('1',True),1000)
        self.assertEqual(report.quantity('2Mi'),2*1024**2)

    def test_changed_observations_and_unfinished_campaign_refuse(self):
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory)
            (root/'campaign-manifest.json').write_text(json.dumps({'status':'running'}))
            with self.assertRaisesRegex(ValueError,'not finished'):
                report.analyze(root)
            (root/'observations.jsonl').write_text('invented changed bytes')
            (root/'campaign-manifest.json').write_text(json.dumps({'status':'completed','observation_sha256':hashlib.sha256(b'original').hexdigest()}))
            with self.assertRaisesRegex(ValueError,'hash mismatch'):
                report.analyze(root)

    def test_both_outputs_reproduce_byte_for_byte_from_verified_synthetic_archive(self):
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory);(root/'runs').mkdir()
            (root/'runs'/'invented.json').write_bytes(b'{}\n')
            runs=[{'run_id':'invented','session_id':'synthetic-fixture','fault_type':'normal','quality':'clean',
                   'started_at':1,'ended_at':4,'source_record':'invented.json',
                   'source_sha256':hashlib.sha256(b'{}\n').hexdigest()}]
            observations=[{'at':2,'run_id':'invented','features':{'amf_cpu_cores':0},'source_at':{'amf_cpu_cores':2},'collector_missing':False}]
            (root/'observations.jsonl').write_text('\n'.join(json.dumps(r) for r in observations)+'\n')
            (root/'campaign-runs.json').write_text(json.dumps(runs))
            (root/'campaign-manifest.json').write_text(json.dumps({'status':'completed','observation_sha256':report.sha(root/'observations.jsonl'),
                'interval_seconds':2,'counts':{'normal':1},'started_at':1,'ended_at':4,'estimated_seconds':3,'synthetic':True}))
            (root/'monitoring-resource-usage.json').write_text('[]')
            (root/'pilot-report.json').write_text('{}')
            report.analyze(root)
            self.assertTrue(json.loads((root/'dataset-manifest.json').read_text())['synthetic'])
            first={n:(root/n).read_bytes() for n in ('samples.csv','windows.csv','dataset-manifest.json','feature-ablation.json')}
            report.analyze(root)
            self.assertEqual(first,{n:(root/n).read_bytes() for n in first})

    def test_membership_and_frozen_generator_tampering_refuse_before_export(self):
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory)
            (root/'observations.jsonl').write_bytes(b'')
            (root/'campaign-runs.json').write_bytes(b'[]')
            plan={'status':'failed','observation_sha256':report.sha(root/'observations.jsonl'),
                  'campaign_runs_sha256':hashlib.sha256(b'original').hexdigest()}
            (root/'campaign-manifest.json').write_text(json.dumps(plan))
            with self.assertRaisesRegex(ValueError,'campaign runs hash mismatch'):
                report.analyze(root)
            plan['campaign_runs_sha256']=report.sha(root/'campaign-runs.json')
            plan['generator_sha256']={'campaign.py':hashlib.sha256(b'original').hexdigest()}
            (root/'campaign.py').write_bytes(b'changed')
            (root/'campaign-manifest.json').write_text(json.dumps(plan))
            with self.assertRaisesRegex(ValueError,'collector generator hash mismatch'):
                report.analyze(root,root)
            self.assertFalse((root/'windows.csv').exists())
