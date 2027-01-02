#!/usr/bin/env python3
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
"""Finite fixed-provider HTTP generator study. Never starts or connects to HugeGraph."""

import hashlib
import importlib.util
from pathlib import Path
import tempfile
import unittest

SOURCE = Path(__file__).resolve().parents[1] / 'components/http/generator-workflow.py'
spec = importlib.util.spec_from_file_location('generator_workflow', SOURCE)
workflow = importlib.util.module_from_spec(spec)
spec.loader.exec_module(workflow)


class GeneratorDependenciesTest(unittest.TestCase):
    def test_worker_hashes_and_mounts_only_the_hoisted_runtime_package(self):
        with tempfile.TemporaryDirectory() as tmp:
            prefix = Path(tmp).resolve()
            src = prefix / 'node_modules/@hugegraph/hgbench'
            frozen = []
            for base, name in [(prefix, 'commander'), (src, 'zod')]:
                package = base / 'node_modules' / name
                package.mkdir(parents=True)
                (package / 'index.js').write_bytes(b'fixture')
                frozen.append({'path': 'node_modules/' + name + '/index.js',
                               'bytes': 7, 'sha256': hashlib.sha256(b'fixture').hexdigest()})
            packages = workflow.generator_dependencies(src, frozen)
            workflow.validate_inventory(src, frozen, packages)
            self.assertEqual(workflow.generator_dependency_mounts(src, packages),
                             [(prefix / 'node_modules/commander', '/node_modules/commander:ro')])
            (prefix / 'node_modules/commander/index.js').write_bytes(b'changed')
            with self.assertRaisesRegex(ValueError, 'inventory-changed'):
                workflow.validate_inventory(src, frozen, packages)
