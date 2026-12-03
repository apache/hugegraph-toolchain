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

import os
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = (Path(__file__).resolve().parents[2] / "hugegraph-loader/assembly/static/bin"
          / "utf8-bom-to-utf8.sh")
BOM = b"\xef\xbb\xbf"


class LoaderBomTest(unittest.TestCase):
    def convert(self, root, target, **kwargs):
        return subprocess.run(["bash", str(SCRIPT), target], cwd=root,
                              capture_output=True, text=True, timeout=10, **kwargs)

    def test_converts_literal_filenames_without_changing_other_bytes(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            inputs = {"ordinary.csv": BOM + b"alpha\n", "with space.csv": BOM + b"beta",
                      "with\nnewline.csv": BOM + b"gamma\r\n", "plain.csv": b"text without BOM",
                      "embedded.csv": b"start\n" + BOM + b"end\n", "empty.csv": b""}
            for name, content in inputs.items():
                (root / name).write_bytes(content)

            result = self.convert(root, ".")
            self.assertEqual(0, result.returncode, result.stderr)
            self.assertIn("Conversion completed", result.stdout)
            for name, content in inputs.items():
                with self.subTest(name=name):
                    self.assertEqual(content.removeprefix(BOM), (root / name).read_bytes())

    def test_accepts_single_dash_prefixed_filename_and_empty_directory(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            single = root / "-input.csv"
            single.write_bytes(BOM + b"data\n")
            (root / "empty").mkdir()
            self.assertEqual(0, self.convert(root, "-input.csv").returncode)
            self.assertEqual(b"data\n", single.read_bytes())
            self.assertEqual(0, self.convert(root, "empty").returncode)

    def test_does_not_report_success_after_find_or_conversion_failure(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            result = self.convert(root, "missing.csv")
            self.assertNotEqual(0, result.returncode)
            self.assertNotIn("Conversion completed", result.stdout)
            self.assertIn("missing.csv", result.stderr)

            target = root / "file.csv"
            target.write_bytes(BOM + b"data\n")
            tool_dir = root / "bin"
            tool_dir.mkdir()
            sed = tool_dir / "sed"
            sed.write_text("#!/usr/bin/env bash\n"
                           'if [[ "$1" == --version ]]; then exit 0; fi\n'
                           "echo 'conversion failed' >&2\nexit 73\n")
            sed.chmod(0o755)
            result = self.convert(root, target.name, env={**os.environ,
                                  "PATH": str(tool_dir) + os.pathsep + os.environ["PATH"]})
            self.assertNotEqual(0, result.returncode)
            self.assertNotIn("Conversion completed", result.stdout)
            self.assertIn("conversion failed", result.stderr)
            self.assertEqual(BOM + b"data\n", target.read_bytes())
