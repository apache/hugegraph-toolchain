# Licensed to the Apache Software Foundation (ASF) under one or more
# contributor license agreements. See the NOTICE file distributed with
# this work for additional information regarding copyright ownership.
# The ASF licenses this file to You under the Apache License, Version 2.0
# (the "License"); you may not use this file except in compliance with
# the License. You may obtain a copy of the License at
# http://www.apache.org/licenses/LICENSE-2.0
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
import argparse
import importlib.util
import json
from pathlib import Path
import shutil
import tempfile
import unittest
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[1]


def module(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    result = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(result)
    return result


g = module('graph_dataset_tests', ROOT / 'tools/graph-dataset.py')
unit = module('graph_dataset_archive_fixture', ROOT / 'tests-normative/test_ldbc_reference_prepare.py')


@unittest.skipUnless(shutil.which('zstd') and shutil.which('curl'), 'archive components required')
class GraphDatasetTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        person = '|'.join(unit.bridge.schema()[0]['person']['basic']) + '\n' + unit.ROWS['person'] + '\n'
        person += '2|Grace|Hopper|female|0|1|127.0.0.1|Browser\n'
        source = unit.fixture(root, {'graph/dynamic/person_0_0.csv': person,
            'graph/dynamic/person_knows_person_0_0.csv': 'Person.id|Person.id|creationDate\n' + unit.PERSON + '|2|1\n'})
        original = json.loads(source[0].read_text())['assets'][0]
        descriptor = g.read(ROOT / 'benchmarks/graph-query-v0.1/datasets.json')
        asset = {**original, 'id': 'initial-sf1', 'scale': '1', 'url': descriptor['datasets'][0]['asset']['url']}
        descriptor['datasets'][0]['asset'] = asset
        reader = g.read
        def read(path):
            return descriptor if Path(path).name == 'datasets.json' else reader(path)
        args = argparse.Namespace(scale=1, out=str(root/'prepared-data'), cache=str(source[2]),
            max_seconds=60, max_bytes=8*1024**2, reserve_free_bytes=0, max_download_bytes=1024**2,
            seed=3346, pool_size=2, dry_run=False, resume=False)
        self.args = args
        self.reader = reader
        patched = patch.object(g, 'read', side_effect=read)
        patched.start()
        self.addCleanup(patched.stop)

    def test_real_archive_preparation_projection_and_metadata_only_reuse(self):
        # Hand-authored framing/semantics fixture, not an SF1 benchmark result.
        args, reader = self.args, self.reader
        result = g.prepare(args)
        self.assertEqual(result['scaleFactor'], 1)
        self.assertEqual(result['vertices'], 9)
        self.assertFalse(result['targetImported'])
        projection = Path(args.out)/'reference-csv'
        self.assertEqual(sorted(p.name for p in projection.rglob('*.csv')),
            ['person_0_0.csv', 'person_knows_person_0_0.csv'])
        answers = reader(Path(args.out)/'reference.json')
        self.assertEqual(answers['dataset']['scaleFactor'], 1)
        self.assertEqual(len(answers['pools']), 5)
        args.resume = True
        with patch.object(g.converter, 'convert', side_effect=AssertionError('Do not re-read completed data')):
            self.assertTrue(g.prepare(args)['reused'])
        (Path(args.out)/'reference.json').write_text('{}')
        with self.assertRaisesRegex(ValueError, 'metadata changed'):
            g.prepare(args)

    def test_resume_reuses_sealed_shards_after_different_preparation_times(self):
        args = self.args
        root = Path(args.out)
        original = g.converter.Graph.row
        def interrupt(graph, table, *row):
            if table == 'person_likes_post':
                raise KeyboardInterrupt()
            return original(graph, table, *row)
        # Simulate time spent in the download/inventory phase of the first invocation.
        clock = Mock()
        clock.monotonic.side_effect = lambda: 10 if (root / 'inventory.json').exists() else 0
        with patch.object(g, 'time', clock), patch.object(g.converter.Graph, 'row', interrupt):
            with self.assertRaises(KeyboardInterrupt):
                g.prepare(args)
        args.resume = True
        g.prepare(args)
        self.assertGreater(self.reader(root/'prepared/prepare-manifest.json')['reusedShards'], 0)

    def test_resume_rejects_truncated_reference_before_sealing_dataset(self):
        args = self.args
        root = Path(args.out)
        with patch.object(g.reference, 'export', side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
            g.prepare(args)
        (root/'reference.json').write_bytes(b'{"pools":')
        args.resume = True
        with self.assertRaises(ValueError):
            g.prepare(args)
        self.assertFalse((root/'dataset.json').exists())

    def test_legacy_receipt_cannot_reuse_a_truncated_reference_with_a_matching_digest(self):
        args = self.args
        result = g.prepare(args)
        root = Path(args.out)
        ref = root/'reference.json'
        ref.write_bytes(b'{"broken":')
        result['artifacts']['reference.json'] = g.reference.digest(ref)
        (root/'dataset.json').write_text(json.dumps(result))
        args.resume = True
        with self.assertRaises(ValueError):
            g.prepare(args)

    def test_resume_after_reference_export_uses_the_matching_file(self):
        args = self.args
        first = g.prepare(args)
        (Path(args.out)/'dataset.json').unlink()
        args.resume = True
        with patch.object(g.reference, 'export', side_effect=AssertionError('Already exported')):
            self.assertEqual(g.prepare(args), first)


class GraphDatasetPlanTests(unittest.TestCase):
    def test_default_source_and_dry_run_have_no_disk_or_network_effects(self):
        with tempfile.TemporaryDirectory() as temporary:
            out = Path(temporary)/'absent'
            args = argparse.Namespace(scale=1, out=str(out), cache=None, max_seconds=None, max_bytes=None,
                reserve_free_bytes=None, max_download_bytes=None, seed=3346, pool_size=128, dry_run=True, resume=False)
            with patch.object(g.assets, 'acquire_resumable', side_effect=AssertionError('No download')):
                result = g.prepare(args)
            self.assertFalse(out.exists())
            self.assertEqual(result['scaleFactor'], 1)
            self.assertEqual(result['targetRequests'], 0)
            self.assertEqual(result['descriptor']['asset']['scale'], '1')


if __name__ == '__main__':
    unittest.main()
