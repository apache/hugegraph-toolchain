#!/usr/bin/env python3
#
# Licensed to the Apache Software Foundation (ASF) under one or more
# contributor license agreements. See the NOTICE file distributed with this
# work for additional information regarding copyright ownership. The ASF
# licenses this file to You under the Apache License, Version 2.0 (the
# "License"); you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
# WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
# License for the specific language governing permissions and limitations
# under the License.
#
"""Exercise the offline check without a live graph or a Tools installation."""

import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


class BackupInventoryTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        self.directory = root / "backup"
        self.directory.mkdir()
        self.manifest = root / "inventory.json"
        (self.directory / "vertices0").write_bytes(b"points")

    def invoke(self, action, error=None):
        script = Path(__file__).with_name("backup_inventory.py")
        result = subprocess.run([sys.executable, script, action, self.directory, self.manifest],
                                capture_output=True, text=True, check=False)
        self.assertEqual(1 if error else 0, result.returncode, result.stderr)
        if error:
            self.assertIn(error, result.stderr)

    def test_source_without_edges(self):
        self.invoke("record")
        self.invoke("check")

    def test_missing_edge_shard(self):
        shard = self.directory / "edges1"
        shard.write_bytes(b"relation")
        self.invoke("record")
        shard.unlink()
        self.invoke("check", "Missing: edges1")

    def test_truncated_replaced_and_extra_files(self):
        data = self.directory / "edges8.zip"
        data.write_bytes(b"original")
        self.invoke("record")
        data.write_bytes(b"orig")
        self.invoke("check", "Changed: edges8.zip")
        data.write_bytes(b"modified")
        self.invoke("check", "Changed: edges8.zip")
        data.write_bytes(b"original")
        (self.directory / "vertices2").touch()
        self.invoke("check", "Unexpected: vertices2")

    def test_preserve_original_inventory(self):
        self.invoke("record")
        original = self.manifest.read_bytes()
        (self.directory / "vertices0").write_bytes(b"changed")
        self.invoke("record", str(self.manifest))
        self.assertEqual(original, self.manifest.read_bytes())
        self.manifest = self.directory / "inventory.json"
        self.invoke("record", "outside")
        self.assertFalse(self.manifest.exists())

    def test_incomplete_source(self):
        (self.directory / "vertices0").unlink()
        self.invoke("record", "No files")
        (self.directory / ".hugegraph-backup").touch()
        self.invoke("record", ".hugegraph-backup")
        self.assertFalse(self.manifest.exists())

    def test_invalid_size(self):
        (self.directory / "vertices0").write_bytes(b"x")
        self.invoke("record")
        files = json.loads(self.manifest.read_text(encoding="utf-8"))
        for size in (True, 1.0):
            with self.subTest(size=size):
                files["vertices0"][0] = size
                self.manifest.write_text(json.dumps(files), encoding="utf-8")
                self.invoke("check", "Invalid inventory entry: vertices0")

    def test_duplicate_entries(self):
        self.invoke("record")
        entry = self.manifest.read_text(encoding="utf-8")
        self.assertIn("vertices0", json.loads(entry))
        self.manifest.write_text('{"vertices0": [],' + entry[1:], encoding="utf-8")
        self.invoke("check", "Duplicate file name")


if __name__ == "__main__":
    unittest.main()
