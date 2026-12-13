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

import json
import os
from pathlib import Path
import shutil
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
            source = root / "input"
            source.mkdir()
            inputs = {"ordinary.csv": BOM + b"alpha\n", "with space.csv": BOM + b"beta",
                      "with\nnewline.csv": BOM + b"gamma\r\n", "plain.csv": b"text without BOM",
                      "embedded.csv": b"start\n" + BOM + b"end\n", "empty.csv": b"",
                      "partial-bom.csv": BOM[:2], "bom.csv": BOM}
            for name, content in inputs.items():
                (source / name).write_bytes(content)
            (source / "ordinary.csv").chmod(0o640)
            outside = root / "linked.csv"
            outside.write_bytes(BOM + b"untouched\n")
            link = source / "symlink.csv"
            link.symlink_to(outside)

            result = self.convert(root, source.name)
            self.assertEqual(0, result.returncode, result.stderr)
            self.assertIn("Conversion completed", result.stdout)
            for name, content in inputs.items():
                with self.subTest(name=name):
                    self.assertEqual(content.removeprefix(BOM), (source / name).read_bytes())
            self.assertEqual(0o640, (source / "ordinary.csv").stat().st_mode & 0o777)
            self.assertTrue(link.is_symlink())
            self.assertEqual(BOM + b"untouched\n", outside.read_bytes())
            self.assertEqual(set(inputs) | {link.name}, {path.name for path in source.iterdir()})

    def install_non_gnu_sed(self, tool_dir):
        sed = tool_dir / "sed"
        sed.write_text("""#!/usr/bin/env python3
import os
from pathlib import Path
import subprocess
import sys

args = sys.argv[1:]
if args == ["--version"]:
    raise SystemExit(1)
style = os.environ["TEST_SED_STYLE"]
if style == "noop":
    raise SystemExit(0)
if style in {"separate", "backup"} and args[:3] == ["-i", "", "-e"]:
    expression, *files = args[3:]
elif style == "optional" and args[:2] == ["-i", "-e"]:
    expression, *files = args[2:]
else:
    raise SystemExit("wrong in-place syntax for this sed")
for name in files:
    content = subprocess.check_output([os.environ["TEST_REAL_SED"], "-e", expression, name])
    Path(name).write_bytes(content)
    if style == "backup":
        Path(name + ".backup").touch()
""", encoding="utf-8")
        sed.chmod(0o755)

    def test_probes_non_gnu_sed_without_using_input_files(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            tool_dir = root / "bin"
            tool_dir.mkdir()
            probe_root = root / "probes"
            probe_root.mkdir()
            self.install_non_gnu_sed(tool_dir)
            target = root / "input.csv"
            real_sed = shutil.which("sed")
            env = {**os.environ, "PATH": str(tool_dir) + os.pathsep + os.environ["PATH"],
                   "TMPDIR": str(probe_root), "TEST_REAL_SED": real_sed}
            for style in ("separate", "optional", "noop", "backup"):
                with self.subTest(style=style):
                    target.write_bytes(BOM + b"data\n")
                    result = self.convert(root, target.name, env={**env, "TEST_SED_STYLE": style})
                    if style in {"noop", "backup"}:
                        self.assertNotEqual(0, result.returncode)
                        self.assertNotIn("Conversion completed", result.stdout)
                        self.assertIn("Could not determine sed in-place syntax", result.stderr)
                        self.assertEqual(BOM + b"data\n", target.read_bytes())
                        self.assertFalse(target.with_suffix(".csv.backup").exists())
                    else:
                        self.assertEqual(0, result.returncode, result.stderr)
                        self.assertEqual(b"data\n", target.read_bytes())
                    self.assertEqual([], list(probe_root.iterdir()))

    def test_non_gnu_probe_does_not_depend_on_a_writable_tmpdir(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            tool_dir = root / "bin"
            tool_dir.mkdir()
            self.install_non_gnu_sed(tool_dir)
            mktemp = tool_dir / "mktemp"
            mktemp.write_text("""#!/usr/bin/env python3
import json
import os
import sys

with open(os.environ["TEST_MKTEMP_LOG"], "a", encoding="utf-8") as log:
    print(json.dumps(sys.argv[1:]), file=log)
os.execv(os.environ["TEST_REAL_MKTEMP"], [os.environ["TEST_REAL_MKTEMP"], *sys.argv[1:]])
""", encoding="utf-8")
            mktemp.chmod(0o755)
            invalid_tmpdir = root / "not a directory"
            invalid_tmpdir.write_bytes(b"do not touch")
            probe_log = root / "mktemp.log"
            env = {**os.environ, "PATH": str(tool_dir) + os.pathsep + os.environ["PATH"],
                   "TMPDIR": str(invalid_tmpdir), "TEST_REAL_SED": shutil.which("sed"),
                   "TEST_SED_STYLE": "separate", "TEST_REAL_MKTEMP": shutil.which("mktemp"),
                   "TEST_MKTEMP_LOG": str(probe_log)}
            empty = root / "empty"
            empty.mkdir()

            with self.subTest("empty input skips the private probe"):
                result = self.convert(root, empty.name, env=env)
                self.assertEqual(0, result.returncode, result.stderr)
                self.assertFalse(probe_log.exists())

            with self.subTest("missing input reports the traversal error"):
                probe_log.unlink(missing_ok=True)
                result = self.convert(root, "missing.csv", env=env)
                self.assertNotEqual(0, result.returncode)
                self.assertIn("missing.csv", result.stderr)
                self.assertNotIn("Conversion completed", result.stdout)
                self.assertFalse(probe_log.exists())

            with self.subTest("a private probe next to the input works"):
                probe_log.unlink(missing_ok=True)
                source = root / "input\nfiles"
                source.mkdir()
                target = source / "-leading dash.csv"
                target.write_bytes(BOM + b"data\n")
                outside = root / "outside.csv"
                outside.write_bytes(BOM + b"untouched\n")
                link = source / "linked.csv"
                link.symlink_to(outside)

                result = self.convert(root, source.name, env=env)
                self.assertEqual(0, result.returncode, result.stderr)
                self.assertEqual("", result.stderr)
                self.assertEqual(b"data\n", target.read_bytes())
                self.assertEqual(BOM + b"untouched\n", outside.read_bytes())
                self.assertTrue(link.is_symlink())
                self.assertEqual(b"do not touch", invalid_tmpdir.read_bytes())
                calls = [json.loads(line) for line in probe_log.read_text().splitlines()]
                self.assertEqual(2, len(calls))
                self.assertEqual(invalid_tmpdir, Path(calls[0][-1]).parent)
                self.assertEqual(source, root / Path(calls[1][-1]).parent)
                self.assertEqual({target, link}, set(source.iterdir()))

    def test_accepts_single_dash_prefixed_filename_and_empty_directory(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            single = root / "-input.csv"
            single.write_bytes(BOM + b"data\n")
            (root / "empty").mkdir()
            self.assertEqual(0, self.convert(root, "-input.csv").returncode)
            self.assertEqual(b"data\n", single.read_bytes())
            self.assertEqual(0, self.convert(root, "empty").returncode)

    def test_leaves_unmarked_file_and_hard_link_in_place(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            source = root / "input"
            source.mkdir()
            plain = source / "plain.bin"
            content = b"\x00" + BOM + b"data without a final newline"
            plain.write_bytes(content)
            alias = root / "hard-link.bin"
            os.link(plain, alias)
            before = plain.stat()
            marked = source / "marked.txt"
            marked.write_bytes(BOM + b"convert me")

            result = self.convert(root, source.name)
            self.assertEqual(0, result.returncode, result.stderr)
            self.assertEqual(b"convert me", marked.read_bytes())
            self.assertEqual(content, plain.read_bytes())
            self.assertTrue(plain.samefile(alias))
            self.assertEqual(before.st_mtime_ns, plain.stat().st_mtime_ns)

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
