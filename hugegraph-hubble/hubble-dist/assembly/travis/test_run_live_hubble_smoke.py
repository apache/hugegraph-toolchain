#!/usr/bin/env python3
#
# Licensed to the Apache Software Foundation (ASF) under one or more
# contributor license agreements.  See the NOTICE file distributed with
# this work for additional information regarding copyright ownership.
# The ASF licenses this file to You under the Apache License, Version 2.0
# (the "License"); you may not use this file except in compliance with
# the License.  You may obtain a copy of the License at
#
#    http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#

import csv
import importlib.util
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock


SCRIPT = Path(__file__).with_name("run_live_hubble_smoke.py")
SPEC = importlib.util.spec_from_file_location("run_live_hubble_smoke", SCRIPT)
SMOKE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(SMOKE)


class UrlValidationTest(unittest.TestCase):

    SENTINEL = "URL_INPUT_SECRET_7aQ"
    ENCODED = "".join(f"%{ord(char):02x}" for char in SENTINEL)

    @classmethod
    def invalid_urls(cls):
        return [
            f"https://user:{cls.ENCODED}@example.invalid/prefix",
            f"https://{cls.ENCODED}@example.invalid/prefix",
            f"https://user%40{cls.ENCODED}/prefix",
            f"https://example.invalid/prefix?token={cls.ENCODED}",
            f"https://example.invalid/prefix#{cls.ENCODED}",
            f"https://example.invalid/prefix\n{cls.SENTINEL}",
            f"file:///tmp/{cls.SENTINEL}"
        ]

    def assert_no_secret(self, text):
        self.assertNotIn(self.SENTINEL, text)
        self.assertNotIn(self.ENCODED, text)

    @staticmethod
    def guarded_environment(root):
        guard = root / "guards"
        guard.mkdir()
        marker = root / "forbidden-action.txt"
        (guard / "sitecustomize.py").write_text(
            "import os, pathlib, subprocess, tempfile, urllib.request\n"
            "def forbidden(*args, **kwargs):\n"
            "    pathlib.Path(os.environ['TEST_ACTION_MARKER']).write_text('attempted')\n"
            "    raise RuntimeError('Forbidden runtime action')\n"
            "urllib.request.OpenerDirector.open = forbidden\n"
            "subprocess.Popen = forbidden\n"
            "tempfile.mkdtemp = forbidden\n", encoding="utf-8")
        env = {**os.environ, "PYTHONPATH": str(guard), "PYTHONDONTWRITEBYTECODE": "1",
               "TEST_ACTION_MARKER": str(marker), "HUBBLE_URL": "http://127.0.0.1:8088",
               "HUBBLE_SMOKE_SERVER_URL": "http://127.0.0.1:8080"}
        return env, marker

    def test_public_urls_preserve_origins_and_deployment_prefixes(self):
        for url in ("http://127.0.0.1:8088", "https://example.invalid/deployment/hubble/",
                    "http://[::1]:8080/prefix%20name"):
            self.assertEqual(url, SMOKE.public_http_url(url, "hubbleUrl"))

    def test_invalid_url_diagnostic_is_only_the_field_name(self):
        urls = self.invalid_urls() + ["https://@example.invalid/", "https://example.invalid/?",
                                      "https://example.invalid/#", "https:example.invalid",
                                      "https://example.invalid:bad/", "https://[broken"]
        for index, url in enumerate(urls):
            with self.subTest(case=index):
                with self.assertRaises(ValueError) as error:
                    SMOKE.public_http_url(url, "serverUrl")
                self.assertEqual("Invalid serverUrl", str(error.exception))
                self.assert_no_secret(str(error.exception))

    def test_main_validates_before_runtime_report_http_or_archive_setup(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "existing.json"
            output.write_text('{"status":"passed"}', encoding="utf-8")
            with mock.patch("sys.argv", [str(SCRIPT), "unused.tar.gz", "--hubble-url", self.invalid_urls()[0],
                                         "--json-output", str(output)]), \
                    mock.patch.object(SMOKE, "require_safe_archive_extraction") as archive, \
                    mock.patch.object(SMOKE, "request") as request, \
                    mock.patch.object(SMOKE, "is_healthy") as health, \
                    mock.patch.object(SMOKE.tempfile, "mkdtemp") as runtime, \
                    mock.patch.object(SMOKE.subprocess, "Popen") as start, \
                    mock.patch("sys.stderr", new_callable=io.StringIO) as stderr:
                with self.assertRaises(SystemExit) as error:
                    SMOKE.main()
            self.assertEqual(2, error.exception.code)
            self.assertEqual("Invalid hubbleUrl\n", stderr.getvalue())
            for action in (archive, request, health, runtime, start):
                action.assert_not_called()
            report = json.loads(output.read_text())
            self.assertEqual("failed", report["status"])
            self.assertEqual("url-validation", report["stage"])
            self.assertEqual("invalid-input", report.get("error_type"))
            self.assert_no_secret(output.read_text())

    def test_independent_python_cli_rejects_secrets_before_any_runtime_action(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env, marker = self.guarded_environment(root)
            for field in ("hubble", "server"):
                for index, url in enumerate(self.invalid_urls()):
                    with self.subTest(field=field, case=index):
                        output = root / f"{field}-{index}.json"
                        output.write_text('{"status":"passed"}', encoding="utf-8")
                        result = subprocess.run([sys.executable, str(SCRIPT), "unused.tar.gz",
                                                 f"--{field}-url", url, "--json-output", str(output)],
                                                env=env, capture_output=True, text=True, check=False)
                        self.assertEqual(2, result.returncode)
                        self.assertEqual("", result.stdout)
                        self.assertEqual(f"Invalid {field}Url\n", result.stderr)
                        report = json.loads(output.read_text())
                        self.assertEqual("failed", report["status"])
                        self.assertNotIn("hubble_url", report)
                        self.assertNotIn("server_url", report)
                        for text in (result.stdout, result.stderr, output.read_text()):
                            self.assert_no_secret(text)
                        self.assertFalse(marker.exists())

    def test_invalid_cli_atomically_replaces_a_real_read_only_old_report(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env, marker = self.guarded_environment(root)
            output = root / "read-only.json"
            output.write_text('{"status":"passed"}', encoding="utf-8")
            output.chmod(0o444)
            old_inode = output.stat().st_ino
            result = subprocess.run([sys.executable, str(SCRIPT), "unused.tar.gz", "--hubble-url",
                                     self.invalid_urls()[0], "--json-output", str(output)],
                                    env=env, capture_output=True, text=True, check=False)
            self.assertEqual(2, result.returncode)
            self.assertEqual("", result.stdout)
            self.assertEqual("Invalid hubbleUrl\n", result.stderr)
            self.assertEqual("failed", json.loads(output.read_text())["status"])
            self.assertNotEqual(old_inode, output.stat().st_ino)
            self.assertEqual([], list(root.glob(".read-only.json.*.tmp")))
            self.assertFalse(marker.exists())
            self.assert_no_secret(result.stderr + output.read_text())

    def test_real_os_write_failure_removes_stale_success_and_preserves_exit_two(self):
        try:
            import resource
            import signal
        except ImportError:
            self.skipTest("POSIX resource limits are required for the OS write-failure case")

        def forbid_file_growth():
            signal.signal(signal.SIGXFSZ, signal.SIG_IGN)
            resource.setrlimit(resource.RLIMIT_FSIZE, (0, 0))

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env, marker = self.guarded_environment(root)
            evidence = root / self.SENTINEL
            evidence.mkdir()
            output = evidence / "read-only.json"
            output.write_text('{"status":"passed"}', encoding="utf-8")
            output.chmod(0o444)
            result = subprocess.run([sys.executable, str(SCRIPT), "unused.tar.gz", "--hubble-url",
                                     self.invalid_urls()[0], "--json-output", str(output)],
                                    env=env, preexec_fn=forbid_file_growth,
                                    capture_output=True, text=True, check=False)
            self.assertEqual(2, result.returncode)
            self.assertEqual("", result.stdout)
            self.assertEqual("Invalid hubbleUrl\nURL validation failure evidence could not be saved\n", result.stderr)
            self.assertFalse(output.exists())
            self.assertEqual([], list(evidence.iterdir()))
            self.assertFalse(marker.exists())
            self.assert_no_secret(result.stdout + result.stderr)

    def test_unwritable_destination_reports_a_fixed_diagnostic_without_echoing_path(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env, marker = self.guarded_environment(root)
            blocker = root / self.SENTINEL
            blocker.write_text("not a directory", encoding="utf-8")
            result = subprocess.run([sys.executable, str(SCRIPT), "unused.tar.gz", "--server-url",
                                     self.invalid_urls()[0], "--json-output", str(blocker / "report.json")],
                                    env=env, capture_output=True, text=True, check=False)
            self.assertEqual(2, result.returncode)
            self.assertEqual("", result.stdout)
            self.assertEqual("Invalid serverUrl\nURL validation failure evidence could not be saved\n", result.stderr)
            self.assert_no_secret(result.stdout + result.stderr)
            self.assertFalse(marker.exists())

    def test_valid_preflight_preserves_existing_evidence_without_runtime_actions(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env, marker = self.guarded_environment(root)
            env.update(HUBBLE_URL="https://example.invalid/prefix/hubble/",
                       HUBBLE_SMOKE_SERVER_URL="https://example.invalid/prefix/server/")
            output = root / "existing.json"
            original = '{"status":"passed","historical":true}'
            output.write_text(original, encoding="utf-8")
            result = subprocess.run([sys.executable, str(SCRIPT), "unused.tar.gz", "--validate-urls",
                                     "--json-output", str(output)], env=env, capture_output=True,
                                    text=True, check=False)
            self.assertEqual(0, result.returncode)
            self.assertEqual("", result.stdout + result.stderr)
            self.assertEqual(original, output.read_text())
            self.assertFalse(marker.exists())

    def test_shell_preflight_rejects_secrets_and_invalidates_old_success_before_startup(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env, marker = self.guarded_environment(root)
            tarball = root / "candidate.tar.gz"
            tarball.write_bytes(b"not used by preflight")
            runtime = root / "runtime"
            runtime.mkdir()
            node = root / "forbidden-node"
            node.write_text("#!/bin/sh\nprintf 'attempted' > \"$TEST_ACTION_MARKER\"\nexit 91\n", encoding="utf-8")
            node.chmod(0o755)
            env.update(PYTHON=sys.executable, NODE=str(node), TMPDIR=str(runtime))
            wrapper = SCRIPT.with_name("verify-hubble-issue-694.sh")
            for field in ("hubble", "server"):
                for index, url in enumerate(self.invalid_urls()):
                    with self.subTest(field=field, case=index):
                        evidence = root / f"evidence-{field}-{index}"
                        evidence.mkdir()
                        manifest = evidence / "manifest.json"
                        manifest.write_text('{"status":"passed"}', encoding="utf-8")
                        manifest.chmod(0o444)
                        (evidence / "live-hubble-smoke.json").write_text('{"status":"passed"}', encoding="utf-8")
                        invocation_env = {**env, "HUBBLE_694_EVIDENCE_DIR": str(evidence)}
                        server = "http://127.0.0.1:8080"
                        if field == "hubble":
                            invocation_env["HUBBLE_URL"] = url
                        else:
                            server = url
                        result = subprocess.run(["bash", str(wrapper), str(tarball), server],
                                                env=invocation_env, capture_output=True, text=True, check=False)
                        self.assertEqual(2, result.returncode)
                        self.assertEqual("", result.stdout)
                        self.assertEqual(f"Invalid {field}Url\n", result.stderr)
                        report = json.loads(manifest.read_text())
                        self.assertEqual("failed", report["status"])
                        self.assertEqual("url-validation", report["stage"])
                        self.assertEqual([], list(runtime.iterdir()))
                        self.assertFalse((evidence / "ui").exists())
                        self.assertFalse((evidence / "logs").exists())
                        self.assertFalse(marker.exists())
                        for text in [result.stdout, result.stderr] + [p.read_text() for p in evidence.glob("*.json")]:
                            self.assert_no_secret(text)


class SchemaWriteEvidenceTest(unittest.TestCase):

    def test_permission_evidence_distinguishes_created_from_conflict(self):
        for conflicted in (False, True):
            with self.subTest(conflicted=conflicted):
                response = None if conflicted else {"status": 200, "data": {}}
                with mock.patch.object(SMOKE, "ignore_conflict", return_value=response), \
                        mock.patch.object(SMOKE, "server_json", return_value={"name": "proof_person"}):
                    checks, _ = SMOKE.create_schema("http://hubble", "http://server", "DEFAULT", "g", "proof")
                by_name = {check["name"]: check for check in checks}
                self.assertEqual(0 if conflicted else 3, by_name["hubble-schema-propertykeys"]["created_count"])
                self.assertEqual(not conflicted, by_name["hubble-schema-vertexlabel"]["created"])
                self.assertEqual(not conflicted, by_name["hubble-schema-edgelabel"]["created"])

    def test_rejected_business_write_does_not_publish_created_evidence(self):
        with mock.patch.object(SMOKE, "ignore_conflict", return_value={"status": 403, "message": "denied"}):
            with self.assertRaises(RuntimeError):
                SMOKE.create_schema("http://hubble", "http://server", "DEFAULT", "g", "proof")


class ArchiveExtractionTest(unittest.TestCase):

    def test_missing_data_filter_fails_before_opening_archive(self):
        with mock.patch.object(tarfile, "data_filter", None, create=True), \
                mock.patch.object(tarfile, "open") as open_archive:
            with self.assertRaisesRegex(RuntimeError, "tarfile.data_filter"):
                SMOKE.extract_archive(Path("hubble.tar.gz"), Path("runtime"))
            open_archive.assert_not_called()

    def test_cli_rejects_unsupported_python_before_runtime_setup(self):
        with mock.patch.object(tarfile, "data_filter", None, create=True), \
                mock.patch("sys.argv", [str(SCRIPT), "hubble.tar.gz"]), \
                mock.patch.object(SMOKE, "is_healthy") as is_healthy, \
                mock.patch.object(tempfile, "mkdtemp") as create_work_dir, \
                mock.patch("sys.stderr", new_callable=io.StringIO) as stderr:
            with self.assertRaises(SystemExit) as error:
                SMOKE.main()
            self.assertEqual(2, error.exception.code)
            self.assertIn("upgrade to the latest security patch", stderr.getvalue())
            is_healthy.assert_not_called()
            create_work_dir.assert_not_called()

    def test_sequential_symlink_escape_is_rejected(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            work = root / "runtime"
            work.mkdir()
            tarball = root / "escape.tar.gz"
            with tarfile.open(tarball, "w:gz") as archive:
                for name, target in (("pivot", "."), ("pivot/escape", "..")):
                    member = tarfile.TarInfo(name)
                    member.type = tarfile.SYMTYPE
                    member.linkname = target
                    archive.addfile(member)
                member = tarfile.TarInfo("pivot/escape/escaped")
                member.size = 7
                archive.addfile(member, io.BytesIO(b"outside"))
            # Each entry passes the old preflight before any links exist.
            with tarfile.open(tarball) as archive:
                for member in archive.getmembers():
                    SMOKE.assert_safe_tar_member(member, work)

            with self.assertRaises(tarfile.FilterError):
                SMOKE.extract_archive(tarball, work)
            self.assertFalse((root / "escaped").exists())

    def test_internal_symbolic_and_hard_links_are_preserved(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            work = root / "runtime"
            work.mkdir()
            tarball = root / "hubble.tar.gz"
            home_name = "apache-hugegraph-hubble-fixture"
            with tarfile.open(tarball, "w:gz") as archive:
                member = tarfile.TarInfo(f"{home_name}/lib/payload")
                member.size = 7
                archive.addfile(member, io.BytesIO(b"fixture"))
                for name, target, kind in (
                        ("current", "lib", tarfile.SYMTYPE),
                        ("copy", f"{home_name}/lib/payload", tarfile.LNKTYPE)):
                    member = tarfile.TarInfo(f"{home_name}/{name}")
                    member.type = kind
                    member.linkname = target
                    archive.addfile(member)

            home = SMOKE.extract_tarball(tarball, work)
            self.assertEqual(work / home_name, home)
            self.assertTrue((home / "current").is_symlink())
            self.assertEqual(b"fixture", (home / "current/payload").read_bytes())
            self.assertEqual(b"fixture", (home / "copy").read_bytes())


class HubbleReadinessTest(unittest.TestCase):

    def test_configure_endpoint_uses_registered_server_options(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            conf_dir = home / "conf"
            conf_dir.mkdir()
            conf = conf_dir / "hugegraph-hubble.properties"
            conf.write_text(
                "server.host=localhost\n"
                "server.port=8088\n"
                "pd.enabled=true\n",
                encoding="utf-8"
            )

            SMOKE.configure_hubble_endpoint(
                home,
                "http://127.0.0.1:19088",
                "0.0.0.0",
                "http://127.0.0.1:18080"
            )

            configured = conf.read_text(encoding="utf-8")
            self.assertIn("server.host=0.0.0.0", configured)
            self.assertIn("server.port=19088", configured)
            self.assertNotIn("hubble.host=", configured)
            self.assertNotIn("hubble.port=", configured)
            self.assertNotIn("server.address=", configured)

    def test_readiness_rejects_spa_html(self):
        self.assertFalse(SMOKE.is_hubble_readiness_response(
            '<div id="root"></div>'))

    def test_readiness_requires_about_response_shape(self):
        self.assertFalse(SMOKE.is_hubble_readiness_response(
            {"status": 200, "data": {"name": "hugegraph-hubble"}}))
        self.assertFalse(SMOKE.is_hubble_readiness_response({
            "status": 200,
            "data": {"name": "HugeGraph-Hubble", "version": "3.0.0"}
        }))
        self.assertTrue(SMOKE.is_hubble_readiness_response({
            "status": 200,
            "data": {"name": "hugegraph-hubble", "version": "3.0.0"}
        }))

    @mock.patch.object(SMOKE, "request")
    def test_preflight_uses_strict_about_api(self, request):
        request.return_value = '<div id="root"></div>'

        self.assertFalse(SMOKE.is_healthy("http://127.0.0.1:8088"))
        request.assert_called_once_with(
            "GET", "http://127.0.0.1:8088/about", timeout=2)


class LoginIdentityEvidenceTest(unittest.TestCase):

    def test_identity_mismatch_does_not_disclose_login_response_token(self):
        token = "LOGIN_RESPONSE_TOKEN_SENTINEL_9x"
        with mock.patch.object(SMOKE, "request", return_value={
                "status": 200, "data": {"user_name": "wrong-account", "token": token}}) as request:
            with self.assertRaisesRegex(RuntimeError, "identity does not match") as error:
                SMOKE.run_login_checks("http://hubble", "requested", "test-secret")
        self.assertNotIn(token, str(error.exception))
        self.assertNotIn("wrong-account", str(error.exception))
        request.assert_called_once()


class RuntimeFailureEvidenceTest(unittest.TestCase):

    CANARY = "SYNTHETIC_SMOKE_PRIVATE_TEXT"

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.output = self.root / "report.json"

    def run_failure(self, *args, exit_code=1, use_explicit_work_dir=True):
        work_dir_args = ["--work-dir", str(self.root)] if use_explicit_work_dir else []
        with mock.patch.object(sys, "argv", [str(SCRIPT), self.CANARY, *work_dir_args,
                                             "--json-output", str(self.output), *args]), \
                mock.patch.object(sys, "stderr", new_callable=io.StringIO) as stderr:
            with self.assertRaises(SystemExit) as exit:
                SMOKE.main()
        self.assertEqual(exit_code, exit.exception.code)
        self.assertFalse(self.CANARY in stderr.getvalue(), "Sensitive text reached stderr")
        report = json.loads(stderr.getvalue())
        if self.output.is_file():
            saved = self.output.read_text(encoding="utf-8")
            self.assertFalse(self.CANARY in saved, "Sensitive text reached the evidence file")
            self.assertEqual(report, json.loads(saved))
        return report

    def test_http_failure_has_status_without_reading_body_or_publishing_old_check_payloads(self):
        body = mock.Mock(wraps=io.BytesIO(self.CANARY.encode()))
        error = SMOKE.urllib.error.HTTPError("http://fixture.invalid", 401, self.CANARY, {}, body)
        passed = {"name": "hubble-readiness", "status": "passed", "detail": self.CANARY}
        with mock.patch.object(SMOKE, "wait_for_health"), \
                mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[passed]), \
                mock.patch.object(SMOKE, "request", side_effect=error):
            report = self.run_failure("--skip-start", "--loader-flow")

        self.assertTrue(self.output.is_file())
        self.assertEqual("failed", report["status"])
        self.assertEqual("hubble-login", report["stage"])
        self.assertEqual("http-error", report["error_type"])
        self.assertEqual(401, report["http_status"])
        self.assertEqual([{"name": "hubble-readiness", "status": "passed"}], report["checks"])
        self.assertNotIn("data_prefix", report)
        body.read.assert_not_called()

    def test_loader_failure_reports_completed_checks_and_fixed_step(self):
        with mock.patch.object(SMOKE, "wait_for_health"), \
                mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[]), \
                mock.patch.object(SMOKE, "run_login_checks", return_value=[]), \
                mock.patch.object(SMOKE, "run_server_login", return_value=[]), \
                mock.patch.object(SMOKE, "run_server_checks", return_value=[]), \
                mock.patch.object(SMOKE, "request", return_value={"status": 200, "data": {"detail": self.CANARY}}), \
                mock.patch.object(SMOKE, "server_json", return_value={"name": "fixture_person"}), \
                mock.patch.object(SMOKE, "upload_csv", side_effect=RuntimeError(self.CANARY)):
            report = self.run_failure("--skip-start", "--loader-flow", "--data-prefix", "fixture")

        self.assertEqual("loader-flow", report["stage"])
        self.assertEqual("check-failed", report["error_type"])
        self.assertEqual("upload-csv", report["step"])
        self.assertEqual([{"name": name, "status": "passed"} for name in (
            "hubble-schema-propertykeys", "hubble-schema-vertexlabel", "hubble-schema-edgelabel",
            "server-direct-schema-vertexlabel")], report["checks"])

    def test_schema_edge_transport_failure_keeps_prior_checks(self):
        def request(method, url, body=None):
            if url.endswith("/edgelabels"):
                raise SMOKE.urllib.error.URLError(self.CANARY)
            return {"status": 200, "data": {}}

        with mock.patch.object(SMOKE, "wait_for_health"), \
                mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[]), \
                mock.patch.object(SMOKE, "run_login_checks", return_value=[]), \
                mock.patch.object(SMOKE, "run_server_login", return_value=[]), \
                mock.patch.object(SMOKE, "run_server_checks", return_value=[]), \
                mock.patch.object(SMOKE, "request", side_effect=request):
            report = self.run_failure("--skip-start", "--loader-flow")
        self.assertEqual("loader-flow", report["stage"])
        self.assertEqual("network-error", report["error_type"])
        self.assertEqual("schema-edgelabel", report["step"])
        self.assertEqual([{"name": "hubble-schema-propertykeys", "status": "passed"},
                          {"name": "hubble-schema-vertexlabel", "status": "passed"}], report["checks"])

    def test_query_transport_failure_keeps_gremlin_and_scalar_checks(self):
        schema = {"vl_person": "person", "el_knows": "knows"}
        def request(method, url, body=None):
            if url.endswith("/gremlin-query"):
                count = 3 if "g.V()" in body["content"] else 2
                data = {"table_view": {"rows": [{"result": count}]}}
            elif url.endswith("/config"):
                data = {"server_capabilities_verified": True, "cypher_enabled": True}
            elif ("/cypher?" in url and SMOKE.urllib.parse.parse_qs(
                    SMOKE.urllib.parse.urlsplit(url).query).get("cypher") == ["RETURN 1 AS value"]):
                data = {"json_view": {"data": [{"value": 1}]},
                        "table_view": {"header": ["value"], "rows": [{"value": 1}]}}
            else:
                raise SMOKE.urllib.error.URLError(self.CANARY)
            return {"status": 200, "data": data}

        with mock.patch.object(SMOKE, "wait_for_health"), \
                mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[]), \
                mock.patch.object(SMOKE, "run_login_checks", return_value=[]), \
                mock.patch.object(SMOKE, "run_server_login", return_value=[]), \
                mock.patch.object(SMOKE, "run_server_checks", return_value=[]), \
                mock.patch.object(SMOKE, "create_schema", return_value=([], schema)), \
                mock.patch.object(SMOKE, "upload_csv", return_value=(1, 2)), \
                mock.patch.object(SMOKE, "configure_mapping"), \
                mock.patch.object(SMOKE, "wait_for_load_task", return_value=(3, {}, {})), \
                mock.patch.object(SMOKE, "run_server_label_count", side_effect=[3, 2]), \
                mock.patch.object(SMOKE, "request", side_effect=request):
            report = self.run_failure("--skip-start", "--loader-flow")
        self.assertEqual("loader-flow", report["stage"])
        self.assertEqual("network-error", report["error_type"])
        self.assertEqual("cypher-vertex-views", report["step"])
        self.assertEqual(["hubble-gremlin-vertices-count", "hubble-gremlin-edges-count",
                          "hubble-cypher-scalar"], [check["name"] for check in report["checks"][-3:]])
        self.assertTrue(all(check["status"] == "passed" for check in report["checks"]))

    def test_business_auth_failure_keeps_only_a_valid_status(self):
        for value, expected in ((403, 403), (872398723, None), (self.CANARY, None)):
            with self.subTest(expected=expected):
                response = {"status": value, "message": self.CANARY, "data": {"token": self.CANARY}}
                with mock.patch.object(SMOKE, "wait_for_health"), \
                        mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[]), \
                        mock.patch.object(SMOKE, "request", return_value=response):
                    report = self.run_failure("--skip-start")

                self.assertEqual("hubble-login", report["stage"])
                self.assertEqual("unexpected-response", report["error_type"])
                self.assertEqual(expected, report.get("business_status"))

    def test_readiness_timeout_keeps_last_http_status_without_its_reason(self):
        error = SMOKE.urllib.error.HTTPError("http://fixture.invalid", 503, self.CANARY,
                                            {}, io.BytesIO())
        with mock.patch.object(SMOKE, "request", side_effect=error), \
                mock.patch.object(SMOKE.time, "time", side_effect=[0, 0, 11]), \
                mock.patch.object(SMOKE.time, "sleep"):
            report = self.run_failure("--skip-start", "--data-prefix", "fixture")

        self.assertEqual("readiness", report["stage"])
        self.assertEqual("readiness-timeout", report["error_type"])
        self.assertEqual("http-error", report["cause_type"])
        self.assertEqual(503, report["http_status"])

    def test_launcher_output_is_discarded_even_when_cleanup_fails(self):
        home = self.root / "fixture"
        bin_dir = home / "bin"
        bin_dir.mkdir(parents=True)
        start = bin_dir / "start-hubble.sh"
        start.write_text('#!/bin/sh\nprintf "%s\\n" "$TEST_SMOKE_CANARY"\nexit 7\n', encoding="utf-8")
        start.chmod(0o755)
        # A missing stop script produces an IO error whose path must also stay private.
        (bin_dir / "pid").touch()
        with mock.patch.object(SMOKE, "is_healthy", return_value=False), \
                mock.patch.object(SMOKE, "extract_tarball", return_value=home), \
                mock.patch.object(SMOKE, "configure_hubble_endpoint"), \
                mock.patch.dict(os.environ, TEST_SMOKE_CANARY=self.CANARY):
            report = self.run_failure()

        self.assertEqual("startup", report["stage"])
        self.assertEqual("launcher-exit", report["error_type"])
        self.assertEqual(7, report["exit_code"])
        self.assertEqual("local-io-error", report["cleanup_error_type"])
        self.assertFalse((self.root / "hubble-live-smoke.log").exists())

    def test_foreground_spawn_failure_cleans_only_confirmed_unstarted_runtime(self):
        for interrupted in (False, True):
            work = self.root / f"runtime-{interrupted}"
            home = work / "fixture"
            # No launcher is installed, so the real Popen raises an OS error.
            (home / "bin").mkdir(parents=True)
            with self.subTest(interrupted=interrupted), \
                    mock.patch.object(SMOKE.tempfile, "mkdtemp", return_value=str(work)), \
                    mock.patch.object(SMOKE, "is_healthy", return_value=False), \
                    mock.patch.object(SMOKE, "extract_tarball", return_value=home), \
                    mock.patch.object(SMOKE, "configure_hubble_endpoint"), \
                    mock.patch.object(SMOKE.subprocess, "Popen", wraps=subprocess.Popen,
                                      side_effect=KeyboardInterrupt(self.CANARY) if interrupted else None) as launch, \
                    mock.patch.object(SMOKE, "wait_for_health") as wait:
                report = self.run_failure("--foreground-start", use_explicit_work_dir=False,
                                          exit_code=130 if interrupted else 1)
                launch.assert_called_once()
                wait.assert_not_called()
                self.assertEqual("startup", report["stage"])
                self.assertEqual(interrupted, work.exists())
                if interrupted:
                    self.assertEqual("interrupted", report["error_type"])
                    self.assertEqual("stop-unverified", report.get("cleanup_error_type"))
                else:
                    self.assertEqual("local-io-error", report["error_type"])
                    self.assertNotIn("cleanup_error_type", report)

    def test_foreground_log_is_private_and_retained_only_for_kept_failures(self):
        home = self.root / "fixture"
        bin_dir = home / "bin"
        bin_dir.mkdir(parents=True)
        for script, body in (("start-hubble.sh", 'printf "%s\\n" "$TEST_SMOKE_CANARY"'),
                             ("stop-hubble.sh", "exit 0")):
            path = bin_dir / script
            path.write_text(f"#!/bin/sh\n{body}\n", encoding="utf-8")
            path.chmod(0o755)
        popen = subprocess.Popen

        def launch(*args, **kwargs):
            process = popen(*args, **kwargs)
            process.wait(timeout=5)
            return process

        for keep, fail in ((False, True), (True, False), (True, True)):
            with self.subTest(keep=keep, fail=fail), \
                    mock.patch.object(SMOKE, "is_healthy", return_value=False), \
                    mock.patch.object(SMOKE, "extract_tarball", return_value=home), \
                    mock.patch.object(SMOKE, "configure_hubble_endpoint"), \
                    mock.patch.object(SMOKE.subprocess, "Popen", side_effect=launch), \
                    mock.patch.object(SMOKE, "wait_for_health",
                                      side_effect=TimeoutError(self.CANARY) if fail else None), \
                    mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[]), \
                    mock.patch.object(SMOKE, "run_login_checks", return_value=[]), \
                    mock.patch.object(SMOKE, "run_server_login", return_value=[]), \
                    mock.patch.object(SMOKE, "run_server_checks", return_value=[]), \
                    mock.patch.dict(os.environ, TEST_SMOKE_CANARY=self.CANARY):
                args = ["--foreground-start"] + (["--keep-work-dir"] if keep else [])
                if fail:
                    report = self.run_failure(*args)
                    self.assertEqual("timeout", report["error_type"])
                else:
                    with mock.patch.object(sys, "argv", [str(SCRIPT), "unused.tar.gz", *args,
                                                         "--work-dir", str(self.root)]), \
                            mock.patch.object(sys, "stdout", new_callable=io.StringIO) as stdout:
                        SMOKE.main()
                    self.assertEqual("passed", json.loads(stdout.getvalue())["status"])
                    self.assertNotIn(self.CANARY, stdout.getvalue())
                logs = list(self.root.glob("hubble-live-smoke-*.log"))
                if keep and fail:
                    self.assertEqual(1, len(logs))
                    self.assertEqual(0o600, logs[0].stat().st_mode & 0o777)
                    self.assertEqual(self.CANARY + "\n", logs[0].read_text(encoding="utf-8"))
                else:
                    self.assertEqual([], logs)

    def test_failure_report_retains_only_the_generated_loader_fixture_prefix(self):
        timestamp = 1760000000
        default_prefix = f"issue_694_{timestamp}"
        for supplied, fail_stage, expected in (
                (None, "loader-flow", default_prefix),
                (None, "analysis-boundary", default_prefix),
                (self.CANARY, "analysis-boundary", None),
                (default_prefix, "analysis-boundary", None)):
            loader_failure = RuntimeError(self.CANARY) if fail_stage == "loader-flow" else None
            with self.subTest(fail_stage=fail_stage, default=supplied is None), \
                    mock.patch.object(SMOKE.time, "time", return_value=timestamp), \
                    mock.patch.object(SMOKE, "wait_for_health"), \
                    mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[]), \
                    mock.patch.object(SMOKE, "run_login_checks", return_value=[]), \
                    mock.patch.object(SMOKE, "run_server_login", return_value=[]), \
                    mock.patch.object(SMOKE, "run_server_checks", return_value=[]), \
                    mock.patch.object(SMOKE, "run_live_function_flow", return_value=[],
                                      side_effect=loader_failure) as loader, \
                    mock.patch.object(SMOKE, "run_analysis_boundary_checks",
                                      side_effect=RuntimeError(self.CANARY)):
                args = [] if supplied is None else ["--data-prefix", supplied]
                report = self.run_failure("--skip-start", "--loader-flow", "--analysis-boundary", *args)
                self.assertEqual(supplied or default_prefix, loader.call_args.args[-1])
                self.assertEqual(fail_stage, report["stage"])
                self.assertEqual(expected, report.get("data_prefix"))

    def test_successful_leave_running_keeps_late_foreground_output_private(self):
        home = self.root / "fixture"
        bin_dir = home / "bin"
        bin_dir.mkdir(parents=True)
        start = bin_dir / "start-hubble.sh"
        start.write_text('#!/bin/sh\nwhile [ ! -f "$TEST_SMOKE_WRITE" ]; do sleep 0.02; done\n'
                         'printf "%s\\n" "$TEST_SMOKE_CANARY"\n', encoding="utf-8")
        start.chmod(0o755)
        write_signal = self.root / "write-foreground-output"
        popen = subprocess.Popen
        process = None

        def launch(*args, **kwargs):
            nonlocal process
            process = popen(*args, **kwargs)
            return process

        try:
            with mock.patch.object(SMOKE, "is_healthy", return_value=False), \
                    mock.patch.object(SMOKE, "extract_tarball", return_value=home), \
                    mock.patch.object(SMOKE, "configure_hubble_endpoint"), \
                    mock.patch.object(SMOKE.subprocess, "Popen", side_effect=launch), \
                    mock.patch.object(SMOKE, "wait_for_health"), \
                    mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[]), \
                    mock.patch.object(SMOKE, "run_login_checks", return_value=[]), \
                    mock.patch.object(SMOKE, "run_server_login", return_value=[]), \
                    mock.patch.object(SMOKE, "run_server_checks", return_value=[]), \
                    mock.patch.object(sys, "argv", [str(SCRIPT), "unused.tar.gz", "--foreground-start",
                                                     "--keep-work-dir", "--leave-running", "--work-dir",
                                                     str(self.root), "--json-output", str(self.output)]), \
                    mock.patch.object(sys, "stdout", new_callable=io.StringIO) as stdout, \
                    mock.patch.dict(os.environ, TEST_SMOKE_CANARY=self.CANARY, TEST_SMOKE_WRITE=str(write_signal)):
                SMOKE.main()
            self.assertIsNone(process.poll())
            write_signal.touch()
            self.assertEqual(0, process.wait(timeout=5))
            self.assertEqual("passed", json.loads(stdout.getvalue())["status"])
            self.assertNotIn(self.CANARY, stdout.getvalue() + self.output.read_text(encoding="utf-8"))
            logs = list(self.root.glob("hubble-live-smoke-*.log"))
            self.assertEqual(1, len(logs))
            log = logs[0]
            self.assertEqual(0o600, log.stat().st_mode & 0o777)
            self.assertEqual(self.CANARY + "\n", log.read_text(encoding="utf-8"))
        finally:
            if process is not None and process.poll() is None:
                process.kill()
                process.wait(timeout=5)

    def test_failed_stop_keeps_runtime_and_preserves_the_original_launcher_error(self):
        for start_exit, expected in ((0, ("cleanup", "stop-exit", 11, None)),
                                     (7, ("startup", "launcher-exit", 7, "stop-exit"))):
            work = self.root / f"runtime-{start_exit}"
            home = work / "fixture"
            bin_dir = home / "bin"
            bin_dir.mkdir(parents=True)
            pid = bin_dir / "pid"
            pid.touch()
            start = bin_dir / "start-hubble.sh"
            stop = bin_dir / "stop-hubble.sh"
            start.write_text(f"#!/bin/sh\nexit {start_exit}\n", encoding="utf-8")
            stop.write_text('#!/bin/sh\nprintf "%s\\n" "$TEST_SMOKE_CANARY" >&2\nexit 11\n', encoding="utf-8")
            start.chmod(0o755)
            stop.chmod(0o755)
            with self.subTest(start_exit=start_exit), \
                    mock.patch.object(SMOKE.tempfile, "mkdtemp", return_value=str(work)), \
                    mock.patch.object(SMOKE, "is_healthy", return_value=False), \
                    mock.patch.object(SMOKE, "extract_tarball", return_value=home), \
                    mock.patch.object(SMOKE, "configure_hubble_endpoint"), \
                    mock.patch.object(SMOKE, "wait_for_health"), \
                    mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[]), \
                    mock.patch.object(SMOKE, "run_login_checks", return_value=[]), \
                    mock.patch.object(SMOKE, "run_server_login", return_value=[]), \
                    mock.patch.object(SMOKE, "run_server_checks", return_value=[]), \
                    mock.patch.object(sys, "stdout", new_callable=io.StringIO), \
                    mock.patch.dict(os.environ, TEST_SMOKE_CANARY=self.CANARY):
                report = self.run_failure(use_explicit_work_dir=False)
                self.assertEqual(expected, (report["stage"], report["error_type"], report["exit_code"],
                                            report.get("cleanup_error_type")))
                self.assertTrue(pid.is_file())
                self.assertTrue(stop.is_file())

    def test_launcher_can_fail_after_forking_without_recording_a_pid(self):
        for leave_running in (False, True):
            work = self.root / f"runtime-{leave_running}"
            home = work / "fixture"
            bin_dir = home / "bin"
            bin_dir.mkdir(parents=True)
            start = bin_dir / "start-hubble.sh"
            start.write_text("""#!/bin/sh
(
    remaining=100
    while [ ! -f "$TEST_SMOKE_WRITE" ] && [ "$remaining" -gt 0 ]; do
        sleep 0.05
        remaining=$((remaining - 1))
    done
    if [ -f "$TEST_SMOKE_WRITE" ]; then printf 'child still alive' > "$TEST_SMOKE_PROOF"; fi
) </dev/null >/dev/null 2>&1 &
exit 7
""", encoding="utf-8")
            start.chmod(0o755)
            stop = bin_dir / "stop-hubble.sh"
            stop.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            stop.chmod(0o755)
            release = self.root / f"allow-child-output-{leave_running}"
            proof = self.root / f"child-output-{leave_running}"
            with self.subTest(leave_running=leave_running):
                try:
                    with mock.patch.object(SMOKE.tempfile, "mkdtemp", return_value=str(work)), \
                            mock.patch.object(SMOKE, "is_healthy", return_value=False), \
                            mock.patch.object(SMOKE, "extract_tarball", return_value=home), \
                            mock.patch.object(SMOKE, "configure_hubble_endpoint"), \
                            mock.patch.dict(os.environ, TEST_SMOKE_WRITE=str(release), TEST_SMOKE_PROOF=str(proof)):
                        args = ("--leave-running",) if leave_running else ()
                        report = self.run_failure(*args, use_explicit_work_dir=False)
                finally:
                    release.touch()
                for _ in range(100):
                    if proof.is_file():
                        break
                    time.sleep(0.02)
                self.assertEqual("child still alive", proof.read_text(encoding="utf-8"))
                self.assertEqual(("startup", "launcher-exit", 7),
                                 (report["stage"], report["error_type"], report["exit_code"]))
                self.assertFalse((bin_dir / "pid").exists())
                self.assertTrue(stop.is_file())
                if leave_running:
                    marker = work / ".hubble-launch-attempted"
                    self.assertTrue(marker.is_file())
                    self.assertEqual(0o600, marker.stat().st_mode & 0o777)
                    self.assertNotIn("cleanup_error_type", report)
                else:
                    self.assertEqual("stop-unverified", report.get("cleanup_error_type"))

    def test_attempt_to_save_evidence_does_not_replace_original_runtime_error(self):
        blocked = self.root / self.CANARY
        blocked.touch()
        self.output = blocked / "report.json"
        with mock.patch.object(SMOKE, "wait_for_health", side_effect=RuntimeError(self.CANARY)):
            report = self.run_failure("--skip-start")

        self.assertEqual("readiness", report["stage"])
        self.assertEqual("check-failed", report["error_type"])
        self.assertFalse(report["evidence_saved"])

    def test_interruption_and_unknown_exit_publish_only_completed_check_names(self):
        passed = {"name": "hubble-readiness", "status": "passed", "detail": self.CANARY}
        for error, kind, exit_code in (
                (KeyboardInterrupt(self.CANARY), "interrupted", 130),
                (SystemExit(self.CANARY), "unexpected-exit", 1),
                (SystemExit(0), "unexpected-exit", 1)):
            with self.subTest(kind=kind), \
                    mock.patch.object(SMOKE, "wait_for_health"), \
                    mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[passed]), \
                    mock.patch.object(SMOKE, "run_login_checks", side_effect=error):
                report = self.run_failure("--skip-start", exit_code=exit_code)
                self.assertTrue(self.output.is_file())
                self.assertEqual("failed", report["status"])
                self.assertEqual("hubble-login", report["stage"])
                self.assertEqual(kind, report["error_type"])
                self.assertEqual([{"name": "hubble-readiness", "status": "passed"}], report["checks"])

    def test_interruption_in_cleanup_cannot_publish_a_success_report(self):
        passed = {"name": "hubble-readiness", "status": "passed", "detail": self.CANARY}
        with mock.patch.object(SMOKE, "wait_for_health"), \
                mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[passed]), \
                mock.patch.object(SMOKE, "run_login_checks", return_value=[]), \
                mock.patch.object(SMOKE, "run_server_login", return_value=[]), \
                mock.patch.object(SMOKE, "run_server_checks", return_value=[]), \
                mock.patch.object(SMOKE, "stop_hubble", side_effect=KeyboardInterrupt(self.CANARY)):
            report = self.run_failure("--skip-start", exit_code=130)

        self.assertTrue(self.output.is_file())
        self.assertEqual("cleanup", report["stage"])
        self.assertEqual("interrupted", report["error_type"])

    def test_atomic_replace_errors_remove_unconfirmed_success(self):
        passed = {"name": "hubble-readiness", "status": "passed", "detail": self.CANARY}
        replace = Path.replace

        for error, kind, exit_code in (
                (KeyboardInterrupt(self.CANARY), "interrupted", 130),
                (SystemExit(self.CANARY), "unexpected-exit", 1),
                (OSError(self.CANARY), "local-io-error", 1)):
            def fail_after_replacement(source, target):
                replace(source, target)
                raise error

            with self.subTest(kind=kind), \
                    mock.patch.object(SMOKE, "wait_for_health"), \
                    mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[passed]), \
                    mock.patch.object(SMOKE, "run_login_checks", return_value=[]), \
                    mock.patch.object(SMOKE, "run_server_login", return_value=[]), \
                    mock.patch.object(SMOKE, "run_server_checks", return_value=[]), \
                    mock.patch.object(Path, "replace", fail_after_replacement):
                report = self.run_failure("--skip-start", exit_code=exit_code)

                self.assertEqual("save-evidence", report["stage"])
                self.assertEqual(kind, report["error_type"])
                self.assertFalse(report["evidence_saved"])
                self.assertEqual([], list(self.root.iterdir()))

    def test_stdout_write_or_flush_failure_rolls_back_the_json_report(self):
        passed = {"name": "hubble-readiness", "status": "passed", "detail": self.CANARY}
        unrelated = self.root / "other-report.json"
        unrelated.write_text("Existing evidence", encoding="utf-8")
        for method, error, kind, exit_code in (
                ("write", KeyboardInterrupt(self.CANARY), "interrupted", 130),
                ("flush", BrokenPipeError(self.CANARY), "local-io-error", 1)):
            with self.subTest(method=method):
                stdout = mock.Mock(spec=io.StringIO)
                stdout.fileno.side_effect = io.UnsupportedOperation()

                def fail_publication(*_):
                    staged = json.loads(self.output.read_text(encoding="utf-8"))
                    self.assertEqual("passed", staged["status"])
                    raise error

                getattr(stdout, method).side_effect = fail_publication
                with mock.patch.object(SMOKE, "wait_for_health"), \
                        mock.patch.object(SMOKE, "run_hubble_only_checks", return_value=[passed]), \
                        mock.patch.object(SMOKE, "run_login_checks", return_value=[]), \
                        mock.patch.object(SMOKE, "run_server_login", return_value=[]), \
                        mock.patch.object(SMOKE, "run_server_checks", return_value=[]), \
                        mock.patch.object(sys, "stdout", stdout):
                    report = self.run_failure("--skip-start", exit_code=exit_code)

                self.assertEqual("publish-stdout", report["stage"])
                self.assertEqual(kind, report["error_type"])
                self.assertFalse(report["evidence_saved"])
                self.assertEqual([{"name": "hubble-readiness", "status": "passed"}], report["checks"])
                self.assertEqual([unrelated], list(self.root.iterdir()))
                self.assertEqual("Existing evidence", unrelated.read_text(encoding="utf-8"))

    def test_shell_does_not_export_runtime_logs_or_overwrite_existing_user_files(self):
        tarball = self.root / "fixture.tar.gz"
        tarball.touch()
        fake_python = self.root / "fixture-python"
        fake_python.write_text("""#!/bin/sh
while [ "$#" -gt 0 ]; do
    case "$1" in
        --validate-urls) exit 0 ;;
        --work-dir) shift; work=$1 ;;
    esac
    shift
done
mkdir -p "$work/apache-hugegraph-hubble-fixture/logs"
touch "$work/hubble-live-smoke.log" "$work/apache-hugegraph-hubble-fixture/logs/hugegraph-hubble.log"
if [ "$TEST_STOP_MODE" != early ]; then
    mkdir "$work/apache-hugegraph-hubble-fixture/bin"
    case "$TEST_STOP_MODE" in
        attempt)
            touch "$work/.hubble-launch-attempted"
            stop="$work/apache-hugegraph-hubble-fixture/bin/stop-hubble.sh"
            printf '#!/bin/sh\\nexit 0\\n' > "$stop"
            chmod 700 "$stop"
            ;;
        unrecorded) ;;
        *) touch "$work/apache-hugegraph-hubble-fixture/bin/pid" ;;
    esac
    case "$TEST_STOP_MODE" in
        exit|nonexec)
            stop="$work/apache-hugegraph-hubble-fixture/bin/stop-hubble.sh"
            printf '#!/bin/sh\\nprintf "%%s\\\\n" "$TEST_SMOKE_CANARY" >&2\\nexit 11\\n' > "$stop"
            if [ "$TEST_STOP_MODE" = exit ]; then chmod 700 "$stop"; fi
            ;;
    esac
fi
exit "$TEST_SMOKE_EXIT"
""", encoding="utf-8")
        fake_python.chmod(0o755)
        fake_node = self.root / "fixture-node"
        fake_node.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
        fake_node.chmod(0o755)
        evidence = self.root / "evidence"
        logs = evidence / "logs"
        logs.mkdir(parents=True)
        existing = logs / "hubble-live-smoke.log"
        existing.write_text("Existing user evidence", encoding="utf-8")
        runtime = self.root / "runtime"
        runtime.mkdir()
        env = {**os.environ, "PYTHON": str(fake_python), "NODE": str(fake_node), "TMPDIR": str(runtime),
               "HUBBLE_URL": "http://127.0.0.1:8088",
               "HUBBLE_694_EVIDENCE_DIR": str(evidence), "TEST_SMOKE_CANARY": self.CANARY}
        for smoke_exit, stop_mode, expected in ((7, "early", 7), (7, "exit", 7), (0, "exit", 1),
                                               (7, "attempt", 7),
                                               (7, "missing", 7), (7, "nonexec", 7),
                                               (0, "missing", 1), (0, "nonexec", 1), (0, "unrecorded", 1)):
            with self.subTest(smoke_exit=smoke_exit, stop_mode=stop_mode):
                result = subprocess.run(["bash", str(SCRIPT.with_name("verify-hubble-issue-694.sh")),
                                         str(tarball)], capture_output=True, text=True, check=False,
                                        env={**env, "TEST_SMOKE_EXIT": str(smoke_exit),
                                             "TEST_STOP_MODE": stop_mode})
                self.assertEqual(expected, result.returncode)
                self.assertEqual("Existing user evidence", existing.read_text(encoding="utf-8"))
                self.assertEqual([existing], list(logs.iterdir()))
                self.assertNotIn(self.CANARY, result.stdout + result.stderr)
                self.assertNotIn("requested smoke checks passed", result.stdout)
                self.assertFalse((evidence / "manifest.json").exists())
                if stop_mode != "early":
                    self.assertIn("runtime directory retained", result.stderr)
                    work, = runtime.iterdir()
                    bin_dir = work / "apache-hugegraph-hubble-fixture" / "bin"
                    self.assertEqual(stop_mode not in {"unrecorded", "attempt"}, (bin_dir / "pid").is_file())
                    self.assertEqual(stop_mode in {"exit", "nonexec", "attempt"},
                                     (bin_dir / "stop-hubble.sh").is_file())
                    shutil.rmtree(work)
                else:
                    self.assertEqual([], list(runtime.iterdir()))


class BoundaryStatusEvidenceTest(unittest.TestCase):

    def test_hubble_success_requires_integer_envelope_status(self):
        for response in ["<html>SPA</html>", [], None, {"vertices": []}, {},
                         {"status": None}, {"status": "200"}, {"status": True}]:
            with self.subTest(response=response), mock.patch.object(SMOKE, "request", return_value=response):
                with self.assertRaisesRegex(RuntimeError, "lacks an integer status"):
                    SMOKE.get_json_status("GET", "http://hubble/api/v1.3/cypher")
        for status in (200, 400, 503):
            with mock.patch.object(SMOKE, "request", return_value={"status": status, "data": {}}):
                self.assertEqual(status, SMOKE.get_json_status("GET", "http://hubble/api/v1.3/cypher"))

    def test_malformed_success_payload_fails_without_echoing_payload(self):
        sentinel = "BOUNDARY_RESPONSE_SECRET_7x"
        for error in (SMOKE.json.JSONDecodeError("bad JSON", sentinel, 0),
                      UnicodeDecodeError("utf8", sentinel.encode(), 0, 1, "invalid")):
            with mock.patch.object(SMOKE, "request", side_effect=error):
                with self.assertRaisesRegex(RuntimeError, "not valid JSON") as failure:
                    SMOKE.get_json_status("GET", "http://hubble/api/v1.3/cypher")
            self.assertNotIn(sentinel, str(failure.exception))

    def test_transport_failure_cannot_be_promoted_by_body_to_success(self):
        for code, body in ((503, b'{"status":200}'), (400, b'legacy error'), (401, b'[]')):
            error = SMOKE.urllib.error.HTTPError("http://hubble", code, "test", {}, io.BytesIO(body))
            with mock.patch.object(SMOKE, "request", side_effect=error):
                self.assertEqual(code, SMOKE.get_json_status("GET", "http://hubble/api/v1.3/cypher"))

    def test_direct_server_raw_json_is_not_required_to_have_hubble_envelope(self):
        raw = {"versions": {"version": "1.7.0"}}
        with mock.patch.object(SMOKE, "request", return_value=raw) as request:
            self.assertIs(raw, SMOKE.server_json("GET", "http://server", "/versions"))
        self.assertEqual(("GET", "http://server/versions", None), request.call_args.args)


class AnalysisBoundaryTest(unittest.TestCase):

    @mock.patch.object(SMOKE, "get_json_status", side_effect=[400, 400])
    def test_environment_dependent_boundaries_are_skipped(self, _status):
        checks = SMOKE.run_analysis_boundary_checks(
            "http://127.0.0.1:8088", "DEFAULT", "hugegraph")

        self.assertEqual(["skipped", "skipped"],
                         [check["status"] for check in checks])
        self.assertEqual([400, 400],
                         [check["http_or_business_status"]
                          for check in checks])

    @mock.patch.object(SMOKE, "get_json_status", side_effect=[200, 503])
    def test_service_failure_is_not_skipped(self, _status):
        with self.assertRaisesRegex(RuntimeError,
                                    "analysis-olap-boundary failed: status 503"):
            SMOKE.run_analysis_boundary_checks(
                "http://127.0.0.1:8088", "DEFAULT", "hugegraph")

    @mock.patch.object(SMOKE, "get_json_status", return_value=200)
    def test_available_boundaries_pass(self, _status):
        checks = SMOKE.run_analysis_boundary_checks(
            "http://127.0.0.1:8088", "DEFAULT", "hugegraph")

        self.assertEqual(["passed", "passed"],
                         [check["status"] for check in checks])


class LoaderFixtureDataTest(unittest.TestCase):

    def test_repeated_vertex_writes_have_identical_properties(self):
        schema = {"vl_person": "smoke_person", "el_knows": "smoke_knows",
                  "pk_name": "smoke_name", "pk_rank": "smoke_rank"}
        mappings = []
        rows = []

        def multipart(_fields, _file_field, _file_name, content):
            rows.extend(csv.DictReader(io.StringIO(content.decode())))
            return b"multipart", "multipart/form-data"

        def request(method, url, body=None, headers=None):
            if url.endswith("/job-manager"):
                data = {"id": 1}
            elif "/upload-file/token?" in url:
                data = {"smoke_edges.csv": "token"}
            elif url.endswith("/upload-file"):
                data = {"id": 2}
            elif url.endswith("/file-setting"):
                data = {"file_setting": {"column_names": list(rows[0])}}
            else:
                data = {}
            if url.endswith("/vertex-mappings"):
                mappings.append(body)
            return {"status": 200, "data": data}

        with mock.patch.object(SMOKE, "request", side_effect=request), \
                mock.patch.object(SMOKE, "encode_multipart", side_effect=multipart):
            SMOKE.upload_csv("http://hubble", "DEFAULT", "graph", "smoke", schema)
            SMOKE.configure_mapping("http://hubble", "DEFAULT", "graph", 1, 2, schema)

        vertices = {}
        for mapping in mappings:
            for row in rows:
                vertex_id = row[mapping["id_fields"][0]]
                properties = {m["mapped_name"]: row[m["column_name"]] for m in mapping["field_mapping"]}
                if vertex_id in vertices:
                    self.assertEqual(vertices[vertex_id], properties, vertex_id)
                vertices[vertex_id] = properties
        self.assertEqual({f"smoke_{name.lower()}": {"smoke_name": name, "smoke_rank": str(rank)}
                          for rank, name in enumerate(("Alice", "Bob", "Carol"), 1)}, vertices)


class QuerySemanticsTest(unittest.TestCase):

    def setUp(self):
        self.schema = {"vl_person": "smoke_person", "el_knows": "smoke_knows",
                       "pk_name": "smoke_name", "pk_rank": "smoke_rank"}
        self.queries = []
        self.cypher_enabled = True
        self.vertices = [
            {"id": "smoke_alice", "label": "smoke_person",
             "properties": {"smoke_name": "Alice", "smoke_rank": 1}},
            {"id": "smoke_bob", "label": "smoke_person",
             "properties": {"smoke_name": "Bob", "smoke_rank": 2}},
            {"id": "smoke_carol", "label": "smoke_person", "properties": {}}]
        self.edges = [{"id": "edge1", "label": "smoke_knows", "source": "smoke_alice", "target": "smoke_bob"},
                      {"id": "edge2", "label": "smoke_knows", "source": "smoke_bob", "target": "smoke_carol"}]

    def graph_result(self, kind):
        if kind == "VERTEX":
            alias = "person"
            rows = [{alias: {"_type": "node", "_id": vertex["id"], "_label": vertex["label"],
                             **vertex["properties"]}} for vertex in self.vertices]
        else:
            alias = "knows"
            rows = [{alias: {"_type": "relationship", "_id": edge["id"], "_label": edge["label"],
                             "_outV": edge["source"], "_inV": edge["target"]}} for edge in self.edges]
        return {"type": kind, "json_view": {"data": rows.copy()},
                "table_view": {"header": [alias], "rows": rows},
                "graph_view": {"vertices": self.vertices.copy(), "edges": self.edges.copy()}}

    def request(self, method, url, body=None):
        if url.endswith("/config"):
            data = {"server_capabilities_verified": True, "cypher_enabled": self.cypher_enabled}
        elif url.endswith("/gremlin-query"):
            self.assertEqual("POST", method)
            count = 3 if "g.V()" in body["content"] else 2
            data = {"table_view": {"rows": [{"result": count}]}}
        elif "/cypher?" in url:
            self.assertEqual("GET", method)
            query = SMOKE.urllib.parse.parse_qs(SMOKE.urllib.parse.urlsplit(url).query)["cypher"][0]
            self.queries.append(query)
            if query == "RETURN 1 AS value":
                data = {"json_view": {"data": [{"value": 1}]},
                        "table_view": {"header": ["value"], "rows": [{"value": 1}]}}
            else:
                data = self.graph_result("VERTEX" if query.endswith(" AS person") else "EDGE")
        elif "/execute-histories?" in url:
            data = {"records": [{"content": q, "status": "SUCCESS"} for q in self.queries]}
        else:
            self.fail(f"Unexpected query request: {method} {url}")
        return {"status": 200, "data": data}

    def run_checks(self, request=None):
        with mock.patch.object(SMOKE, "request", side_effect=request or self.request):
            return SMOKE.run_hubble_query_checks("http://hubble", "http://server", "DEFAULT", "graph",
                                                 self.schema, "smoke")

    def test_query_routes_validate_all_views_and_history(self):
        checks = self.run_checks()
        self.assertEqual(6, len(checks))
        self.assertTrue(all(c["status"] == "passed" for c in checks))
        self.assertEqual(["RETURN 1 AS value", "MATCH (n:`smoke_person`) RETURN n AS person",
                          "MATCH ()-[e:`smoke_knows`]->() RETURN e AS knows"], self.queries)

    def test_disabled_server_skips_only_cypher(self):
        self.cypher_enabled = False
        versions = {"versions": {"core": "1.7.0"}}
        with mock.patch.object(SMOKE, "server_json", return_value=versions) as server_json:
            checks = self.run_checks()
        server_json.assert_called_once_with("GET", "http://server", "/versions")
        self.assertEqual(["passed", "passed", "skipped"], [c["status"] for c in checks])
        self.assertEqual(versions, checks[-1]["server_versions"])
        self.assertEqual([], self.queries)

    def test_enabled_cypher_failure_is_not_skipped(self):
        def request(method, url, body=None):
            if "/cypher?" in url:
                raise RuntimeError("Server query failed")
            return self.request(method, url, body)
        with self.assertRaisesRegex(RuntimeError, "Server query failed"):
            self.run_checks(request)

    def test_unverified_capability_is_not_skipped(self):
        for capabilities in ({"server_capabilities_verified": False, "cypher_enabled": False},
                             {"server_capabilities_verified": True}):
            with self.subTest(capabilities=capabilities):
                def request(method, url, body=None):
                    if url.endswith("/config"):
                        return {"status": 200, "data": capabilities}
                    return self.request(method, url, body)
                with self.assertRaisesRegex(RuntimeError, "unverified"):
                    self.run_checks(request)

    def test_failed_history_is_not_accepted(self):
        def request(method, url, body=None):
            response = self.request(method, url, body)
            if "/execute-histories?" in url:
                response["data"]["records"][0]["status"] = "FAILED"
            return response
        with self.assertRaisesRegex(RuntimeError, "execution history mismatch"):
            self.run_checks(request)

    def test_wrong_gremlin_count_fails(self):
        with mock.patch.object(SMOKE, "run_hubble_gremlin", return_value={"table_view": {"rows": [0]}}):
            with self.assertRaisesRegex(RuntimeError, "Gremlin vertices count"):
                self.run_checks()

    def test_missing_graph_conversion_fails(self):
        result = self.graph_result("VERTEX")
        result["graph_view"]["vertices"] = []
        with self.assertRaisesRegex(RuntimeError, "missing graph view"):
            SMOKE.check_cypher_graph_views(result, self.schema, "smoke", "VERTEX", "person")

    def test_flattened_graph_records_are_rejected(self):
        result = self.graph_result("VERTEX")
        result["table_view"]["rows"] = self.vertices
        with self.assertRaisesRegex(RuntimeError, "row aliases mismatch"):
            SMOKE.check_cypher_graph_views(result, self.schema, "smoke", "VERTEX", "person")

    def test_duplicate_graph_rows_fail(self):
        for kind, resource, alias in [("VERTEX", "vertices", "person"),
                                      ("EDGE", "edges", "knows")]:
            for section, key in [("json_view", "data"), ("table_view", "rows"), ("graph_view", resource)]:
                with self.subTest(kind=kind, view=section):
                    result = self.graph_result(kind)
                    result[section][key].append(result[section][key][0])
                    with self.assertRaisesRegex(RuntimeError, "count mismatch"):
                        SMOKE.check_cypher_graph_views(result, self.schema, "smoke", kind, alias)

    def test_missing_complementary_graph_elements_fail(self):
        for kind, complementary, alias in [("VERTEX", "edges", "person"),
                                           ("EDGE", "vertices", "knows")]:
            with self.subTest(kind=kind):
                result = self.graph_result(kind)
                result["graph_view"][complementary] = []
                with self.assertRaisesRegex(RuntimeError, "graph enrichment"):
                    SMOKE.check_cypher_graph_views(result, self.schema, "smoke", kind, alias)

    def test_loader_flow_invokes_hubble_query_checks(self):
        shortest_path = {"path": ["smoke_alice", "smoke_bob", "smoke_carol"]}
        with mock.patch.object(SMOKE, "create_schema", return_value=([], self.schema)), \
                mock.patch.object(SMOKE, "upload_csv", return_value=(1, 2)), \
                mock.patch.object(SMOKE, "configure_mapping"), \
                mock.patch.object(SMOKE, "wait_for_load_task", return_value=(3, {"status": "SUCCEED"}, {})), \
                mock.patch.object(SMOKE, "run_server_label_count", side_effect=[3, 2]), \
                mock.patch.object(SMOKE, "server_json", return_value=shortest_path), \
                mock.patch.object(SMOKE, "run_hubble_query_checks", return_value=[]) as query_checks:
            SMOKE.run_live_function_flow("http://hubble", "http://server", "DEFAULT", "graph", "smoke")
        query_checks.assert_called_once_with("http://hubble", "http://server", "DEFAULT", "graph",
                                             self.schema, "smoke", progress=mock.ANY)


if __name__ == "__main__":
    unittest.main()
