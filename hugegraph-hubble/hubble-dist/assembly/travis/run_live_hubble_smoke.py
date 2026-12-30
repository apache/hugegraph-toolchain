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

import argparse
import base64
import gzip
import http.cookiejar
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from contextlib import nullcontext
from pathlib import Path


COOKIE_JAR = http.cookiejar.CookieJar()
OPENER = urllib.request.build_opener(
    urllib.request.HTTPCookieProcessor(COOKIE_JAR)
)
SERVER_TOKEN = None


class SmokeFailure(RuntimeError):
    def __init__(self, message, error_type, **diagnostics):
        super().__init__(message)
        self.diagnostics = {"error_type": error_type, **diagnostics}


def status_diagnostic(name, status):
    return {name: status} if type(status) is int and 100 <= status <= 599 else {}


def failure_details(error):
    # The report is public evidence. Never copy an exception's text or body.
    if isinstance(error, KeyboardInterrupt):
        return {"error_type": "interrupted"}
    if isinstance(error, SystemExit):
        return {"error_type": "unexpected-exit"}
    if isinstance(error, SmokeFailure):
        return error.diagnostics
    if isinstance(error, urllib.error.HTTPError):
        return {"error_type": "http-error", **status_diagnostic("http_status", error.code)}
    if isinstance(error, (TimeoutError, subprocess.TimeoutExpired)):
        return {"error_type": "timeout"}
    if isinstance(error, urllib.error.URLError):
        return {"error_type": "network-error"}
    if isinstance(error, (json.JSONDecodeError, UnicodeDecodeError, gzip.BadGzipFile)):
        return {"error_type": "invalid-response"}
    if isinstance(error, OSError):
        return {"error_type": "local-io-error"}
    if isinstance(error, RuntimeError):
        return {"error_type": "check-failed"}
    return {"error_type": "unexpected-error"}


def failed_report(stage, error, checks, fixture_prefix=None):
    report = {
        "status": "failed", "stage": stage, "error": f"{stage} failed",
        **failure_details(error),
        "checks": [{"name": check["name"], "status": check["status"]} for check in checks]
    }
    if fixture_prefix is not None:
        report["data_prefix"] = fixture_prefix
    return report


def unexpected_response(name, response):
    status = response.get("status") if isinstance(response, dict) else None
    return SmokeFailure(f"{name} returned an unexpected response",
                        "unexpected-response", **status_diagnostic("business_status", status))


def public_http_url(value, field):
    # Parse errors may include user input; only the fixed field name is diagnostic.
    def invalid():
        raise ValueError(f"Invalid {field}") from None

    if (not isinstance(value, str) or not re.match(r"^https?://", value, re.I) or
            re.search(r"[\x00-\x20\x7f]", value) or "?" in value or "#" in value):
        invalid()
    try:
        parsed = urllib.parse.urlsplit(value)
        parsed.port  # Validate malformed/out-of-range ports before any HTTP.
    except ValueError:
        invalid()
    if (parsed.scheme not in ("http", "https") or not parsed.hostname or
            parsed.username or parsed.password or
            "@" in urllib.parse.unquote(parsed.netloc)):
        invalid()
    return value


def write_evidence(output, report, on_written=None):
    temporary = None
    try:
        evidence = json.dumps(report, indent=2, sort_keys=True)
        if output is not None:
            output.parent.mkdir(parents=True, exist_ok=True)
            descriptor, name = tempfile.mkstemp(prefix="." + output.name + ".", suffix=".tmp", dir=output.parent)
            temporary = Path(name)
            with os.fdopen(descriptor, "w", encoding="utf-8") as stream:
                stream.write(evidence + "\n")
            # Replacing the directory entry also invalidates a read-only old inode.
            temporary.replace(output)
            temporary = None
        if on_written is not None:
            on_written(evidence)
        return evidence
    except BaseException:
        if output is not None:
            try:
                output.unlink(missing_ok=True)
            except OSError:
                pass
        raise
    finally:
        if temporary is not None:
            try:
                temporary.unlink(missing_ok=True)
            except OSError:
                pass


def discard_stdout():
    # Do not retry buffered success output during interpreter shutdown.
    try:
        with open(os.devnull, "w") as sink:
            os.dup2(sink.fileno(), sys.stdout.fileno())
    except (OSError, ValueError):
        pass


def request(method, url, body=None, headers=None, timeout=10):
    data = None
    merged_headers = {"Accept-Encoding": "identity", **(headers or {})}
    if body is not None:
        if isinstance(body, bytes):
            data = body
        else:
            data = json.dumps(body).encode("utf-8")
            merged_headers = {"Content-Type": "application/json",
                              **merged_headers}
    req = urllib.request.Request(url, data=data, headers=merged_headers,
                                 method=method)
    with OPENER.open(req, timeout=timeout) as response:
        raw_payload = response.read()
        if response.headers.get("Content-Encoding") == "gzip":
            raw_payload = gzip.decompress(raw_payload)
        payload = raw_payload.decode("utf-8")
        content_type = response.headers.get("Content-Type", "")
    if ("application/json" in content_type or "+json" in content_type) and payload:
        return json.loads(payload)
    return payload


def unwrap(response, name):
    if not isinstance(response, dict) or response.get("status") != 200:
        raise unexpected_response(name, response)
    return response.get("data")


def server_json(method, server_url, path, body=None, timeout=10):
    headers = {}
    if SERVER_TOKEN:
        headers["Authorization"] = f"Bearer {SERVER_TOKEN}"
    return request(method, f"{server_url}{path}", body, headers=headers,
                   timeout=timeout)


def is_hubble_readiness_response(response):
    if not isinstance(response, dict) or response.get("status") != 200:
        return False
    data = response.get("data")
    return (isinstance(data, dict) and
            data.get("name") == "hugegraph-hubble" and
            isinstance(data.get("version"), str) and bool(data["version"]))


def wait_for_health(hubble_url, deadline_seconds):
    deadline = time.time() + deadline_seconds
    last_error = None
    while time.time() < deadline:
        try:
            response = request("GET", f"{hubble_url}/about", timeout=3)
            if is_hubble_readiness_response(response):
                return response
            last_error = unexpected_response("Hubble readiness", response)
        except Exception as exc:  # noqa: BLE001 - smoke tool should report final error
            last_error = exc
        time.sleep(1)
    diagnostics = dict(failure_details(last_error)) if last_error is not None else {}
    cause = diagnostics.pop("error_type", None)
    if cause is not None:
        diagnostics["cause_type"] = cause
    raise SmokeFailure("Hubble health did not become UP", "readiness-timeout",
                       **diagnostics)


def is_healthy(hubble_url):
    try:
        response = request("GET", f"{hubble_url}/about", timeout=2)
        return is_hubble_readiness_response(response)
    except Exception:  # noqa: BLE001 - preflight only needs a boolean
        return False


def assert_safe_tar_member(member, work_dir):
    target = (work_dir / member.name).resolve()
    root = work_dir.resolve()
    if target != root and root not in target.parents:
        raise RuntimeError(f"Unsafe tar entry outside work dir: {member.name}")
    if member.islnk() or member.issym():
        link_target = (target.parent / member.linkname).resolve()
        if link_target != root and root not in link_target.parents:
            raise RuntimeError(f"Unsafe tar link outside work dir: {member.name}")


def require_safe_archive_extraction():
    if not callable(getattr(tarfile, "data_filter", None)):
        raise RuntimeError(
            "Safe archive extraction requires Python with tarfile.data_filter; "
            "upgrade to the latest security patch of Python 3.10 or newer "
            "(extraction filters first appeared in 3.9.17, 3.10.12 and 3.11.4). "
            "Unfiltered extraction is not supported."
        )


def extract_archive(tarball, work_dir):
    require_safe_archive_extraction()
    with tarfile.open(tarball) as archive:
        members = archive.getmembers()
        for member in members:
            assert_safe_tar_member(member, work_dir)
        # Recheck each member against links already written during extraction.
        archive.extractall(work_dir, members, filter="data")


def extract_tarball(tarball, work_dir):
    extract_archive(tarball, work_dir)
    homes = [path for path in work_dir.iterdir()
             if path.is_dir() and path.name.startswith("apache-hugegraph-hubble-")]
    if not homes:
        raise RuntimeError(f"Unable to find Hubble home under {work_dir}")
    return homes[0]


def configure_hubble_endpoint(hubble_home, hubble_url, bind_host, server_url):
    parsed = urllib.parse.urlparse(hubble_url)
    host = bind_host or parsed.hostname
    port = parsed.port
    conf = hubble_home / "conf" / "hugegraph-hubble.properties"
    text = conf.read_text(encoding="utf-8")
    lines = []
    replaced_host = False
    replaced_port = False
    replaced_pd_enabled = False
    replaced_direct_url = False
    for line in text.splitlines():
        if host and line.startswith("server.host="):
            lines.append(f"server.host={host}")
            replaced_host = True
        elif port and line.startswith("server.port="):
            lines.append(f"server.port={port}")
            replaced_port = True
        elif line.startswith("pd.enabled="):
            lines.append("pd.enabled=false")
            replaced_pd_enabled = True
        elif line.startswith("server.direct_url="):
            lines.append(f"server.direct_url={server_url}")
            replaced_direct_url = True
        else:
            lines.append(line)
    if host and not replaced_host:
        lines.append(f"server.host={host}")
    if port and not replaced_port:
        lines.append(f"server.port={port}")
    if not replaced_pd_enabled:
        lines.append("pd.enabled=false")
    if not replaced_direct_url:
        lines.append(f"server.direct_url={server_url}")
    conf.write_text("\n".join(lines) + "\n", encoding="utf-8")


def run_hubble_only_checks(hubble_url):
    checks = []
    readiness = request("GET", f"{hubble_url}/about")
    if not is_hubble_readiness_response(readiness):
        raise unexpected_response("Hubble readiness", readiness)
    checks.append({"name": "hubble-readiness", "status": "passed",
                   "detail": readiness})
    root = request("GET", f"{hubble_url}/")
    if '<div id="root"></div>' not in root:
        raise RuntimeError("Hubble root did not serve React root")
    checks.append({"name": "hubble-ui-root", "status": "passed"})
    for route in (
        "/navigation",
        "/graphspace",
        "/gremlin",
        "/algorithms",
        "/asyncTasks",
    ):
        body = request("GET", f"{hubble_url}{route}")
        if '<div id="root"></div>' not in body:
            raise RuntimeError(f"Route did not serve React root: {route}")
        checks.append({"name": f"route:{route}", "status": "passed"})
    return checks


def run_login_checks(hubble_url, username, password):
    checks = []
    api_prefix = f"{hubble_url}/api/v1.3"
    user = unwrap(request("POST", f"{api_prefix}/auth/login", {
        "user_name": username,
        "user_password": password
    }), "hubble-login")
    user_name = (user.get("user_name") or user.get("name") or
                 user.get("id") or "")
    if str(user_name) != username:
        raise RuntimeError("Hubble login identity does not match the requested account")
    checks.append({"name": "hubble-login", "status": "passed",
                   "user": username})

    auth_status = unwrap(request("GET", f"{api_prefix}/auth/status"),
                         "hubble-auth-status")
    if "level" not in auth_status:
        raise unexpected_response("Hubble auth status", auth_status)
    checks.append({"name": "hubble-auth-status", "status": "passed",
                   "level": auth_status.get("level")})
    return checks


def run_server_login(server_url, username, password):
    global SERVER_TOKEN
    auth = f"{username}:{password}"
    basic = base64.b64encode(auth.encode("utf-8")).decode("ascii")
    response = request("POST", f"{server_url}/auth/login", {
        "user_name": username,
        "user_password": password,
        "token_expire": 60 * 60 * 24 * 30
    }, headers={"Authorization": f"Basic {basic}"})
    token = response.get("token") if isinstance(response, dict) else None
    if not token:
        raise unexpected_response("Server login", response)
    SERVER_TOKEN = token
    return [{"name": "server-login", "status": "passed",
             "user": username}]


def run_server_checks(hubble_url, server_url, graph_space, graph_name):
    checks = []
    api_prefix = f"{hubble_url}/api/v1.3"
    for name, path in (
        ("graphspace-list", "graphspaces/list"),
        ("schema-graphview",
         f"graphspaces/{graph_space}/graphs/{graph_name}/schema/graphview"),
        ("job-manager-list",
         f"graphspaces/{graph_space}/graphs/{graph_name}/job-manager"
         "?page_no=1&page_size=10"),
        ("async-task-list",
         f"graphspaces/{graph_space}/graphs/{graph_name}/async-tasks"
         "?page_no=1&page_size=10"),
    ):
        response = request("GET", f"{api_prefix}/{path}")
        if not isinstance(response, dict) or response.get("status") != 200:
            raise unexpected_response(name, response)
        checks.append({"name": name, "status": "passed"})
    versions = request("GET", f"{server_url}/versions")
    checks.append({"name": "server-versions", "status": "passed",
                   "detail_type": type(versions).__name__})
    return checks


def get_json_status(method, url, body=None):
    # Only Hubble's Cypher/OLAP boundary probes call this helper. Their successful
    # HTTP responses use ResponseAdvisor's status envelope; direct Server JSON
    # continues through request/server_json without this restriction.
    try:
        response = request(method, url, body)
    except urllib.error.HTTPError as exc:
        # A transport failure cannot become success because of an untrusted body.
        return exc.code
    except (json.JSONDecodeError, UnicodeDecodeError):
        raise RuntimeError("Hubble boundary response is not valid JSON") from None
    if (not isinstance(response, dict) or
            type(response.get("status")) is not int):
        raise RuntimeError("Hubble boundary response lacks an integer status")
    return response["status"]


def run_analysis_boundary_checks(hubble_url, graph_space, graph_name):
    base = f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/graphs/{graph_name}"
    checks = []

    cypher_status = get_json_status(
        "GET",
        f"{base}/cypher?cypher={urllib.parse.quote('MATCH (n) RETURN n LIMIT 1')}"
    )
    if cypher_status not in (200, 400):
        raise SmokeFailure(f"analysis-cypher-boundary failed: status {cypher_status}",
                           "boundary-status",
                           **status_diagnostic("http_or_business_status", cypher_status))
    checks.append({
        "name": "analysis-cypher-boundary",
        "status": "passed" if cypher_status == 200 else "skipped",
        "http_or_business_status": cypher_status,
        "classification": ("hubble-api-available"
                           if cypher_status == 200 else
                           "boundary-or-environment-dependent")
    })

    olap_status = get_json_status("POST", f"{base}/algorithms/olap", {
        "algorithm": "pagerank",
        "worker": 1,
        "params": {}
    })
    if olap_status not in (200, 400):
        raise SmokeFailure(f"analysis-olap-boundary failed: status {olap_status}",
                           "boundary-status",
                           **status_diagnostic("http_or_business_status", olap_status))
    checks.append({
        "name": "analysis-olap-boundary",
        "status": "passed" if olap_status == 200 else "skipped",
        "http_or_business_status": olap_status,
        "classification": ("hubble-api-available"
                           if olap_status == 200 else
                           "boundary-or-environment-dependent")
    })

    return checks


def ignore_conflict(call):
    try:
        return call()
    except urllib.error.HTTPError as exc:
        if exc.code == 400:
            return None
        raise


def create_schema(hubble_url, server_url, graph_space, graph_name, prefix, progress=None):
    base = (f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/graphs/"
            f"{graph_name}/schema")
    pk_id = f"{prefix}_id"
    pk_name = f"{prefix}_name"
    pk_rank = f"{prefix}_rank"
    vl_person = f"{prefix}_person"
    el_knows = f"{prefix}_knows"

    progress = {} if progress is None else progress
    checks = progress.setdefault("checks", [])
    progress["step"] = "schema-propertykeys"
    created_propertykeys = 0
    for name, data_type in ((pk_id, "TEXT"), (pk_name, "TEXT"),
                            (pk_rank, "INT")):
        body = {"name": name, "data_type": data_type, "cardinality": "SINGLE"}
        response = ignore_conflict(
            lambda body=body: request("POST", f"{base}/propertykeys", body)
        )
        if response is not None:
            unwrap(response, f"create property key {name}")
            created_propertykeys += 1
    checks.append({"name": "hubble-schema-propertykeys", "status": "passed",
                   "created_count": created_propertykeys})

    progress["step"] = "schema-vertexlabel"
    vertex_body = {
        "name": vl_person,
        "id_strategy": "CUSTOMIZE_STRING",
        "properties": [
            {"name": pk_name, "nullable": True},
            {"name": pk_rank, "nullable": True}
        ],
        "primary_keys": [],
        "property_indexes": [],
        "open_label_index": True,
        "style": {"color": "#2B65FF", "icon": "user",
                  "display_fields": []}
    }
    response = ignore_conflict(
        lambda: request("POST", f"{base}/vertexlabels", vertex_body)
    )
    if response is not None:
        unwrap(response, f"create vertex label {vl_person}")
    checks.append({"name": "hubble-schema-vertexlabel", "status": "passed",
                   "label": vl_person, "created": response is not None})

    progress["step"] = "schema-edgelabel"
    edge_body = {
        "name": el_knows,
        "edgelabel_type": "NORMAL",
        "source_label": vl_person,
        "target_label": vl_person,
        "link_multi_times": False,
        "properties": [],
        "sort_keys": [],
        "property_indexes": [],
        "open_label_index": True,
        "style": {"color": "#0EB880", "display_fields": []}
    }
    response = ignore_conflict(
        lambda: request("POST", f"{base}/edgelabels", edge_body)
    )
    if response is not None:
        unwrap(response, f"create edge label {el_knows}")
    checks.append({"name": "hubble-schema-edgelabel", "status": "passed",
                   "label": el_knows, "created": response is not None})

    progress["step"] = "schema-server-verification"
    direct = server_json("GET", server_url,
                         f"/graphs/{graph_name}/schema/vertexlabels/{vl_person}")
    if direct.get("name") != vl_person:
        raise RuntimeError(f"Direct Server schema check failed: {direct}")
    checks.append({"name": "server-direct-schema-vertexlabel",
                   "status": "passed", "label": vl_person})
    return checks, {
        "pk_id": pk_id,
        "pk_name": pk_name,
        "pk_rank": pk_rank,
        "vl_person": vl_person,
        "el_knows": el_knows
    }


def encode_multipart(fields, file_field, file_name, content):
    boundary = "----hubble694" + uuid.uuid4().hex
    parts = []
    for name, value in fields.items():
        parts.append(
            f"--{boundary}\r\n"
            f"Content-Disposition: form-data; name=\"{name}\"\r\n\r\n"
            f"{value}\r\n".encode("utf-8")
        )
    parts.append(
        f"--{boundary}\r\n"
        f"Content-Disposition: form-data; name=\"{file_field}\"; "
        f"filename=\"{file_name}\"\r\n"
        "Content-Type: text/csv\r\n\r\n".encode("utf-8")
    )
    parts.append(content)
    parts.append(f"\r\n--{boundary}--\r\n".encode("utf-8"))
    return b"".join(parts), f"multipart/form-data; boundary={boundary}"


def upload_csv(hubble_url, graph_space, graph_name, prefix, schema):
    job = unwrap(request("POST",
                         f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/"
                         f"graphs/{graph_name}/job-manager",
                         {"job_name": f"{prefix}_job",
                          "job_remarks": "issue_694_live_loader_smoke"}),
                 "create loader job")
    job_id = job["id"]
    file_name = f"{prefix}_edges.csv"
    csv_text = (
        f"source,target,{schema['pk_name']},{schema['pk_rank']},target_name,target_rank\n"
        f"{prefix}_alice,{prefix}_bob,Alice,1,Bob,2\n"
        f"{prefix}_bob,{prefix}_carol,Bob,2,Carol,3\n"
    )
    token_map = unwrap(request(
        "GET",
        f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/graphs/"
        f"{graph_name}/job-manager/"
        f"{job_id}/upload-file/token?names={urllib.parse.quote(file_name)}"
    ), "create upload token")
    token = token_map[file_name]
    multipart_body, content_type = encode_multipart(
        {
            "name": file_name,
            "size": str(len(csv_text.encode("utf-8"))),
            "token": token,
            "total": "1",
            "index": "0"
        },
        "file",
        file_name,
        csv_text.encode("utf-8")
    )
    upload = unwrap(request(
        "POST",
        f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/graphs/"
        f"{graph_name}/job-manager/"
        f"{job_id}/upload-file",
        multipart_body,
        {"Content-Type": content_type}
    ), "upload loader csv")
    file_id = upload["id"]
    unwrap(request(
        "PUT",
        f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/graphs/"
        f"{graph_name}/job-manager/"
        f"{job_id}/upload-file/next-step"
    ), "advance upload step")
    return job_id, file_id


def configure_mapping(hubble_url, graph_space, graph_name, job_id, file_id,
                      schema):
    base = (f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/graphs/"
            f"{graph_name}/job-manager/{job_id}/file-mappings")
    mapping = unwrap(request("POST", f"{base}/{file_id}/file-setting", {
        "has_header": True,
        "format": "CSV",
        "delimiter": ",",
        "charset": "UTF-8",
        "date_format": "yyyy-MM-dd HH:mm:ss",
        "time_zone": "GMT+8",
        "skipped_line": "(^#|^//).*|"
    }), "configure file setting")
    if "source" not in mapping["file_setting"]["column_names"]:
        raise RuntimeError(f"File setting did not read CSV columns: {mapping}")

    null_values = {"checked": ["", "NULL", "null"], "customized": []}
    unwrap(request("POST", f"{base}/{file_id}/vertex-mappings", {
        "label": schema["vl_person"],
        "id_fields": ["source"],
        "field_mapping": [
            {"column_name": schema["pk_name"], "mapped_name": schema["pk_name"]},
            {"column_name": schema["pk_rank"], "mapped_name": schema["pk_rank"]}
        ],
        "value_mapping": [],
        "null_values": null_values
    }), "add source vertex mapping")
    unwrap(request("POST", f"{base}/{file_id}/vertex-mappings", {
        "label": schema["vl_person"],
        "id_fields": ["target"],
        "field_mapping": [
            {"column_name": "target_name", "mapped_name": schema["pk_name"]},
            {"column_name": "target_rank", "mapped_name": schema["pk_rank"]}
        ],
        "value_mapping": [],
        "null_values": null_values
    }), "add target vertex mapping")
    unwrap(request("POST", f"{base}/{file_id}/edge-mappings", {
        "label": schema["el_knows"],
        "source_fields": ["source"],
        "target_fields": ["target"],
        "field_mapping": [],
        "value_mapping": [],
        "null_values": null_values
    }), "add edge mapping")
    unwrap(request("PUT", f"{base}/next-step"), "advance mapping step")
    unwrap(request("POST", f"{base}/load-parameter", {
        "check_vertex": False,
        "insert_timeout": 60,
        "max_parse_errors": 1,
        "max_insert_errors": 1,
        "retry_times": 1,
        "retry_interval": 1
    }), "configure load parameters")


def wait_for_load_task(hubble_url, graph_space, graph_name, job_id, file_id):
    base = (f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/graphs/"
            f"{graph_name}/job-manager/{job_id}/load-tasks")
    tasks = unwrap(request("POST", f"{base}/start?file_mapping_ids={file_id}",
                           {}),
                   "start load task")
    if not tasks:
        raise RuntimeError("Load task start returned no tasks")
    task_id = tasks[0]["id"]
    deadline = time.time() + 90
    last_task = tasks[0]
    while time.time() < deadline:
        last_task = unwrap(request("GET", f"{base}/{task_id}"),
                           "poll load task")
        status = last_task.get("status")
        if status in ("SUCCEED", "FAILED", "STOPPED", "PAUSED"):
            break
        time.sleep(1)
    if last_task.get("status") != "SUCCEED":
        raise RuntimeError(f"Load task did not succeed: {last_task}")
    job = unwrap(request(
        "GET",
        f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/graphs/"
        f"{graph_name}/job-manager/{job_id}"
    ), "poll loader job")
    return task_id, last_task, job


def first_table_value(gremlin_result):
    table = gremlin_result.get("table_view") or gremlin_result.get("tableView")
    if not table:
        raise RuntimeError(f"No table view in gremlin result: {gremlin_result}")
    rows = table.get("data") or table.get("rows") or []
    if not rows:
        raise RuntimeError(f"No rows in gremlin result: {gremlin_result}")
    row = rows[0]
    if isinstance(row, dict):
        return next(iter(row.values()))
    if isinstance(row, list):
        return row[0]
    return row


def run_hubble_gremlin(hubble_url, graph_space, graph_name, content):
    return unwrap(request(
        "POST",
        f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/graphs/"
        f"{graph_name}/gremlin-query",
        {"content": content}
    ), f"Hubble Gremlin {content}")


def run_hubble_cypher(hubble_url, graph_space, graph_name, content):
    return unwrap(request(
        "GET",
        f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/graphs/"
        f"{graph_name}/cypher?{urllib.parse.urlencode({'cypher': content})}"
    ), f"Hubble Cypher {content}")


def check_cypher_records(result, columns, expected_count):
    table = result.get("table_view") or {}
    if table.get("header") != columns:
        raise RuntimeError(f"Cypher column aliases mismatch: {table.get('header')} != {columns}")
    json_rows = (result.get("json_view") or {}).get("data")
    table_rows = table.get("rows")
    for view, rows in (("json", json_rows), ("table", table_rows)):
        if not isinstance(rows, list) or len(rows) != expected_count:
            raise RuntimeError(f"Cypher {view} row count mismatch: {rows}")
        if any(not isinstance(row, dict) or set(row) != set(columns) for row in rows):
            raise RuntimeError(f"Cypher {view} row aliases mismatch: {rows}")
    if json_rows != table_rows:
        raise RuntimeError("Cypher JSON and table records differ")
    return json_rows


def check_cypher_graph_views(result, schema, prefix, kind, alias):
    resource = "vertices" if kind == "VERTEX" else "edges"
    expected_count = 3 if kind == "VERTEX" else 2
    expected_vertices = {f"{prefix}_{name}" for name in ("alice", "bob", "carol")}
    expected_edges = {(f"{prefix}_alice", f"{prefix}_bob", schema["el_knows"]),
                      (f"{prefix}_bob", f"{prefix}_carol", schema["el_knows"])}
    if result.get("type") != kind:
        raise RuntimeError(f"Cypher {resource} result type mismatch: {result}")
    records = check_cypher_records(result, [alias], expected_count)
    cells = [row[alias] for row in records]
    expected_type = "node" if kind == "VERTEX" else "relationship"
    if any(not isinstance(cell, dict) or cell.get("_type") != expected_type or
           cell.get("_id") is None for cell in cells):
        raise RuntimeError(f"Cypher {resource} record values mismatch: {cells}")
    ids = {str(cell["_id"]) for cell in cells}
    graph_elements = (result.get("graph_view") or {}).get(resource)
    if not isinstance(graph_elements, list) or not graph_elements:
        raise RuntimeError(f"Cypher {resource} missing graph view: {result}")
    if len(graph_elements) != expected_count:
        raise RuntimeError(f"Cypher {resource} graph view count mismatch: {graph_elements}")
    if normalize_vertices(graph_elements) != ids:
        raise RuntimeError(f"Cypher {resource} IDs differ in graph view")

    if kind == "VERTEX":
        if ids != expected_vertices or any(cell.get("_label") != schema["vl_person"] for cell in cells):
            raise RuntimeError(f"Cypher vertex record IDs/labels mismatch: {cells}")
        raw_by_id = {str(cell["_id"]): cell for cell in cells}
        graph_by_id = {str(vertex["id"]): vertex.get("properties", {}) for vertex in graph_elements}
        for name, rank in (("Alice", 1), ("Bob", 2)):
            vertex_id = f"{prefix}_{name.lower()}"
            for view, properties in (("record", raw_by_id[vertex_id]), ("graph", graph_by_id[vertex_id])):
                if properties.get(schema["pk_name"]) != name or properties.get(schema["pk_rank"]) != rank:
                    raise RuntimeError(f"Cypher vertex properties mismatch in {view} view: {properties}")
    elif {(str(cell.get("_outV")), str(cell.get("_inV")), cell.get("_label")) for cell in cells} != expected_edges:
        raise RuntimeError(f"Cypher edge record endpoints/labels mismatch: {cells}")

    graph = result.get("graph_view") or {}
    vertices = graph.get("vertices") or []
    edges = graph.get("edges") or []
    if (len(vertices) != len(expected_vertices) or normalize_vertices(vertices) != expected_vertices or
            any(v.get("label") != schema["vl_person"] for v in vertices)):
        raise RuntimeError(f"Cypher graph enrichment vertices mismatch: {graph}")
    if len(edges) != len(expected_edges) or normalize_edges(edges) != expected_edges:
        raise RuntimeError(f"Cypher graph enrichment edges mismatch: {graph}")


def run_hubble_query_checks(hubble_url, server_url, graph_space, graph_name, schema, prefix, progress=None):
    progress = {} if progress is None else progress
    checks = progress.setdefault("checks", [])
    for resource, label, expected in (("vertices", schema["vl_person"], 3),
                                      ("edges", schema["el_knows"], 2)):
        progress["step"] = f"gremlin-{resource}-count"
        step = "V" if resource == "vertices" else "E"
        query = f"g.{step}().hasLabel({json.dumps(label)}).count()"
        actual = first_table_value(run_hubble_gremlin(hubble_url, graph_space, graph_name, query))
        if actual != expected:
            raise RuntimeError(f"Hubble Gremlin {resource} count {actual} != {expected}")
        checks.append({"name": f"hubble-gremlin-{resource}-count", "status": "passed",
                       "count": actual, "expected": expected})

    progress["step"] = "cypher-capabilities"
    capabilities = unwrap(request("GET", f"{hubble_url}/api/v1.3/config"), "Server capabilities")
    if capabilities.get("server_capabilities_verified") is not True:
        raise RuntimeError(f"Hubble Server capabilities are unverified: {capabilities}")
    if capabilities.get("cypher_enabled") is False:
        checks.append({"name": "hubble-cypher-semantics", "status": "skipped",
                       "server_versions": server_json("GET", server_url, "/versions"),
                       "reason": "Selected Server reports cypher_enabled=false"})
        return checks
    if capabilities.get("cypher_enabled") is not True:
        raise RuntimeError(f"Hubble Cypher capability is unverified: {capabilities}")

    queries = ["RETURN 1 AS value",
               f"MATCH (n:`{schema['vl_person']}`) RETURN n AS person",
               f"MATCH ()-[e:`{schema['el_knows']}`]->() RETURN e AS knows"]
    progress["step"] = "cypher-scalar"
    scalar = run_hubble_cypher(hubble_url, graph_space, graph_name, queries[0])
    if check_cypher_records(scalar, ["value"], 1) != [{"value": 1}]:
        raise RuntimeError(f"Hubble Cypher scalar conversion mismatch: {scalar}")
    checks.append({"name": "hubble-cypher-scalar", "status": "passed", "value": 1})
    for query, kind, alias in zip(queries[1:], ("VERTEX", "EDGE"), ("person", "knows")):
        progress["step"] = f"cypher-{kind.lower()}-views"
        result = run_hubble_cypher(hubble_url, graph_space, graph_name, query)
        check_cypher_graph_views(result, schema, prefix, kind, alias)
        checks.append({"name": f"hubble-cypher-{kind.lower()}-views", "status": "passed",
                       "views": ["json", "table", "graph"]})
    progress["step"] = "cypher-history"
    history = unwrap(request(
        "GET", f"{hubble_url}/api/v1.3/graphspaces/{graph_space}/graphs/{graph_name}/"
        "execute-histories?type=2&page_no=1&page_size=3"), "Cypher execution history")
    records = history.get("records") or []
    if (len(records) != 3 or {r.get("content") for r in records} != set(queries) or
            any(r.get("status") != "SUCCESS" for r in records)):
        raise RuntimeError(f"Hubble Cypher execution history mismatch: {history}")
    checks.append({"name": "hubble-cypher-history", "status": "passed", "records": 3})
    return checks


def run_server_label_count(server_url, graph_name, resource, label):
    response = server_json(
        "GET",
        server_url,
        f"/graphs/{graph_name}/graph/{resource}"
        f"?label={urllib.parse.quote(label)}&limit=100"
    )
    values = response.get(resource)
    if not isinstance(values, list):
        raise RuntimeError(f"Unexpected Server {resource} response: {response}")
    return len(values)


def object_id(item):
    if isinstance(item, dict):
        return (item.get("id") or item.get("source") or item.get("target") or
                item.get("name"))
    return item


def normalize_vertices(vertices):
    return {str(object_id(vertex)) for vertex in vertices}


def normalize_edges(edges):
    normalized = set()
    for edge in edges:
        if not isinstance(edge, dict):
            match = re.match(r"^S(.+?)>.*>>S(.+)$", str(edge))
            if match:
                normalized.add((match.group(1), match.group(2), ""))
            else:
                normalized.add((str(edge), "", ""))
            continue
        source = (edge.get("source") or edge.get("sourceId") or
                  edge.get("outV") or edge.get("out"))
        target = (edge.get("target") or edge.get("targetId") or
                  edge.get("inV") or edge.get("in"))
        label = edge.get("label") or edge.get("name") or ""
        normalized.add((str(source), str(target), str(label)))
    return normalized


def edge_pairs_contain(actual_edges, expected_edges):
    for source, target, label in expected_edges:
        if not any(edge_source == source and edge_target == target and
                   (edge_label in ("", label))
                   for edge_source, edge_target, edge_label in actual_edges):
            return False
    return True


def run_live_function_flow(hubble_url, server_url, graph_space, graph_name,
                           prefix, progress=None):
    checks = []
    if progress is None:
        progress = {}
    progress.update(checks=checks, step="create-schema")
    _, schema = create_schema(hubble_url, server_url, graph_space, graph_name,
                              prefix, progress=progress)
    progress["step"] = "upload-csv"
    job_id, file_id = upload_csv(hubble_url, graph_space, graph_name, prefix,
                                 schema)
    checks.append({"name": "hubble-upload-csv", "status": "passed",
                   "job_id": job_id, "file_mapping_id": file_id})
    progress["step"] = "configure-mapping"
    configure_mapping(hubble_url, graph_space, graph_name, job_id, file_id,
                      schema)
    checks.append({"name": "hubble-file-mapping", "status": "passed",
                   "file_mapping_id": file_id})
    progress["step"] = "wait-for-load"
    task_id, task, job = wait_for_load_task(hubble_url, graph_space,
                                            graph_name, job_id, file_id)
    checks.append({"name": "hubble-loader-task", "status": "passed",
                   "task_id": task_id, "task_status": task.get("status"),
                   "job_status": job.get("job_status")})

    progress["step"] = "verify-counts"
    d_vertices = run_server_label_count(server_url, graph_name, "vertices",
                                        schema["vl_person"])
    d_edges = run_server_label_count(server_url, graph_name, "edges",
                                     schema["el_knows"])
    expected_vertices = 3
    expected_edges = 2
    if (d_vertices, d_edges) != (expected_vertices, expected_edges):
        raise RuntimeError("Loader imported unexpected graph size: "
                           f"{(d_vertices, d_edges)} != "
                           f"{(expected_vertices, expected_edges)}")
    checks.append({"name": "server-loader-rest-count",
                   "status": "passed", "vertices": d_vertices,
                   "edges": d_edges, "expected_vertices": expected_vertices,
                   "expected_edges": expected_edges})

    progress["step"] = "query-checks"
    run_hubble_query_checks(hubble_url, server_url, graph_space, graph_name,
                            schema, prefix, progress=progress)

    progress["step"] = "direct-shortest-path"
    direct_shortest = server_json(
        "GET", server_url,
        f"/graphs/{graph_name}/traversers/shortestpath"
        f"?source={urllib.parse.quote(json.dumps(prefix + '_alice'))}"
        f"&target={urllib.parse.quote(json.dumps(prefix + '_carol'))}"
        f"&direction=OUT&label={urllib.parse.quote(schema['el_knows'])}"
        f"&max_depth=3&max_degree=1000&skip_degree=0&capacity=10000"
    )
    expected_vertex_ids = {
        f"{prefix}_alice",
        f"{prefix}_bob",
        f"{prefix}_carol"
    }
    expected_edge_pairs = {
        (f"{prefix}_alice", f"{prefix}_bob", schema["el_knows"]),
        (f"{prefix}_bob", f"{prefix}_carol", schema["el_knows"])
    }
    direct_vertices = direct_shortest.get("vertices") or []
    direct_edges = direct_shortest.get("edges") or []
    direct_path = direct_shortest.get("path") or []
    direct_vertex_ids = normalize_vertices(direct_vertices)
    if direct_vertex_ids and direct_vertex_ids != expected_vertex_ids:
        raise RuntimeError("Server direct shortestPath vertices mismatch: "
                           f"{direct_vertex_ids} != {expected_vertex_ids}")
    direct_edge_set = normalize_edges(direct_edges)
    if direct_edge_set and not edge_pairs_contain(direct_edge_set,
                                                  expected_edge_pairs):
        raise RuntimeError("Server direct shortestPath edges mismatch: "
                           f"{direct_edge_set} missing {expected_edge_pairs}")
    if direct_path and [str(object_id(item)) for item in direct_path] != [
            f"{prefix}_alice", f"{prefix}_bob", f"{prefix}_carol"]:
        raise RuntimeError(f"Server direct shortestPath path mismatch: "
                           f"{direct_path}")
    if not direct_vertices and not direct_path:
        raise RuntimeError(f"Server direct shortestPath returned no path: "
                           f"{direct_shortest}")
    checks.append({"name": "server-direct-shortestpath",
                   "status": "passed", "server_vertices": len(direct_vertices),
                   "server_edges": len(direct_edges),
                   "server_path_objects": len(direct_path),
                   "expected_vertices": sorted(expected_vertex_ids),
                   "expected_edges": sorted(expected_edge_pairs)})
    checks.append({
        "name": "hubble-shortestpath-string-id-followup",
        "status": "skipped",
        "classification": "known-follow-up",
        "reason": ("Hubble shortestPath string-id handling is tracked outside "
                   "the loader auth smoke gate")
    })
    return checks


def stop_hubble(process, hubble_home):
    try:
        if process is not None:
            process.terminate()
            try:
                process.wait(timeout=20)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=20)
    finally:
        if hubble_home is not None:
            if (hubble_home / "bin" / "pid").is_file():
                stopped = subprocess.run([str(hubble_home / "bin" / "stop-hubble.sh")],
                                         stdout=subprocess.DEVNULL,
                                         stderr=subprocess.DEVNULL,
                                         check=False)
                if stopped.returncode != 0:
                    raise SmokeFailure("Hubble stop script failed", "stop-exit",
                                       exit_code=stopped.returncode)
            elif process is None:
                # A daemon can still be running if the launcher failed before writing its PID.
                raise SmokeFailure("Hubble stop could not be verified without a recorded PID", "stop-unverified")


def main():
    parser = argparse.ArgumentParser(description="Run live Hubble issue #694 smoke")
    parser.add_argument("tarball", type=Path)
    parser.add_argument("--server-url", default=os.environ.get("HUBBLE_SMOKE_SERVER_URL",
                                                              "http://127.0.0.1:8080"))
    parser.add_argument("--hubble-url", default=os.environ.get("HUBBLE_URL",
                                                              "http://127.0.0.1:8088"))
    parser.add_argument("--graph", default=os.environ.get("HUGEGRAPH_GRAPH", "hugegraph"))
    parser.add_argument("--work-dir", type=Path)
    parser.add_argument("--keep-work-dir", action="store_true")
    parser.add_argument("--skip-start", action="store_true")
    parser.add_argument("--validate-urls", action="store_true",
                        help="Validate environment/argument URLs without starting or contacting services")
    parser.add_argument("--foreground-start", action="store_true")
    parser.add_argument("--leave-running", action="store_true")
    parser.add_argument("--bind-host")
    parser.add_argument("--loader-flow", action="store_true")
    parser.add_argument("--analysis-boundary", action="store_true")
    parser.add_argument("--graphspace", default=os.environ.get("HUGEGRAPH_GRAPHSPACE",
                                                              "DEFAULT"))
    parser.add_argument("--connection-name")
    parser.add_argument("--data-prefix")
    parser.add_argument("--json-output", type=Path)
    parser.add_argument("--username", default=os.environ.get("HUBBLE_USERNAME",
                                                            "admin"))
    parser.add_argument("--password", default=os.environ.get("HUBBLE_PASSWORD",
                                                            "pa"))
    args = parser.parse_args()

    try:
        hubble_url = public_http_url(args.hubble_url, "hubbleUrl").rstrip("/")
        server_url = public_http_url(args.server_url, "serverUrl").rstrip("/")
    except ValueError as exc:
        # Invalidate old success evidence with a sanitized failure. URL values are
        # never added to this report, including in the shell's preflight mode.
        diagnostic = f"{exc}\n"
        report = {"status": "failed", "stage": "url-validation", "error_type": "invalid-input",
                  "error": str(exc), "checks": []}
        if args.json_output:
            try:
                write_evidence(args.json_output, report)
            except KeyboardInterrupt:
                parser.exit(130, "Interrupted while saving URL validation evidence\n")
            except BaseException:
                diagnostic += "URL validation failure evidence could not be saved\n"
        parser.exit(2, diagnostic)
    if args.validate_urls:
        return

    if not args.skip_start:
        try:
            require_safe_archive_extraction()
        except RuntimeError as exc:
            parser.error(str(exc))

    work_dir = args.work_dir
    created_work_dir = args.work_dir is None
    hubble_home = None
    process = None
    launch_attempted = False
    launcher_log = None
    fixture_prefix = None
    checks = []
    success_report = {
        "tarball": str(args.tarball),
        "hubble_url": hubble_url,
        "server_url": server_url,
        "graph": args.graph,
        "graphspace": args.graphspace,
        "checks": checks
    }

    stage = "runtime-setup"
    failure = None
    loader_progress = {}
    exit_code = 1
    try:
        prefix = args.data_prefix or f"issue_694_{int(time.time())}"
        success_report["data_prefix"] = prefix
        success_report["connection_name"] = args.connection_name or f"{prefix}_conn"
        if created_work_dir:
            work_dir = Path(tempfile.mkdtemp(prefix="hubble-694-live-"))
        if not args.skip_start:
            if is_healthy(hubble_url):
                raise RuntimeError("Hubble URL is already healthy before "
                                   "candidate startup; refusing to validate an "
                                   "unknown existing process")
            work_dir.mkdir(parents=True, exist_ok=True)
            hubble_home = extract_tarball(args.tarball, work_dir)
            success_report["work_dir"] = str(work_dir)
            success_report["hubble_home"] = str(hubble_home)
            configure_hubble_endpoint(hubble_home, hubble_url, args.bind_host,
                                      server_url)
            stage = "startup"
            keep_launcher_log = args.foreground_start and args.keep_work_dir
            capture = (tempfile.NamedTemporaryFile(prefix="hubble-live-smoke-", suffix=".log",
                                                   dir=work_dir, delete=False)
                       if keep_launcher_log else nullcontext(subprocess.DEVNULL))
            with capture as stream:
                if keep_launcher_log:
                    launcher_log = Path(stream.name)
                if args.leave_running:
                    # Tell the wrapper a process may exist even if this invocation fails.
                    (work_dir / ".hubble-launch-attempted").touch(mode=0o600)
                launch_attempted = True
                start_script = str(hubble_home / "bin" / "start-hubble.sh")
                if args.foreground_start:
                    try:
                        process = subprocess.Popen(
                            [start_script, "-f", "true"],
                            cwd=str(hubble_home),
                            stdout=stream,
                            stderr=subprocess.STDOUT,
                            text=True
                        )
                    except OSError:
                        # Popen reports a spawn or exec error without returning a live child.
                        launch_attempted = False
                        raise
                else:
                    result = subprocess.run(
                        [start_script],
                        cwd=str(hubble_home),
                        stdout=stream,
                        stderr=subprocess.STDOUT,
                        text=True,
                        check=False
                    )
                    if result.returncode != 0:
                        raise SmokeFailure("Hubble start script failed", "launcher-exit",
                                           exit_code=result.returncode)

        stage = "readiness"
        wait_for_health(hubble_url, 10 if args.skip_start else 90)
        stage = "hubble-ui"
        checks.extend(run_hubble_only_checks(hubble_url))
        stage = "hubble-login"
        checks.extend(run_login_checks(hubble_url, args.username, args.password))
        stage = "server-login"
        checks.extend(run_server_login(server_url, args.username, args.password))
        stage = "server-checks"
        checks.extend(run_server_checks(hubble_url, server_url, args.graphspace, args.graph))

        if args.loader_flow:
            stage = "loader-flow"
            if not args.data_prefix and re.fullmatch(r"issue_694_[0-9]{1,12}", prefix):
                fixture_prefix = prefix
            checks.extend(run_live_function_flow(hubble_url, server_url, args.graphspace,
                                                 args.graph, prefix, progress=loader_progress))
        if args.analysis_boundary:
            stage = "analysis-boundary"
            checks.extend(run_analysis_boundary_checks(hubble_url, args.graphspace, args.graph))
    except BaseException as exc:
        # CLI publication must also protect a partial report on SIGINT or early exit.
        loader_failed = stage == "loader-flow" and bool(loader_progress)
        if loader_failed:
            checks.extend(loader_progress["checks"])
        failure = failed_report(stage, exc, checks, fixture_prefix)
        if loader_failed:
            failure["step"] = loader_progress["step"]
        if isinstance(exc, KeyboardInterrupt):
            exit_code = 130

    try:
        if not args.leave_running:
            stop_hubble(process, hubble_home if launch_attempted else None)
            if work_dir is not None and created_work_dir and not args.keep_work_dir:
                shutil.rmtree(work_dir, ignore_errors=True)
    except BaseException as exc:
        if failure is None:
            failure = failed_report("cleanup", exc, checks, fixture_prefix)
        else:
            failure["cleanup_error_type"] = failure_details(exc)["error_type"]
        if isinstance(exc, KeyboardInterrupt):
            exit_code = 130

    report = {**success_report, "status": "passed"} if failure is None else failure
    stage = "save-evidence" if args.json_output else "render-evidence"

    def publish_success(evidence):
        nonlocal stage
        stage = "publish-stdout"
        print(evidence, flush=True)

    try:
        evidence = write_evidence(args.json_output, report, publish_success if failure is None else None)
    except BaseException as exc:
        if stage == "publish-stdout":
            discard_stdout()
        if failure is None:
            report = failed_report(stage, exc, checks, fixture_prefix)
        if args.json_output:
            report["evidence_saved"] = False
        if isinstance(exc, KeyboardInterrupt):
            exit_code = 130
        evidence = json.dumps(report, indent=2, sort_keys=True)
    else:
        if failure is None:
            # An intentionally live foreground process can still write to the log.
            if launcher_log is not None and not (args.leave_running and process.poll() is None):
                try:
                    launcher_log.unlink(missing_ok=True)
                except OSError:
                    pass
            return

    print(evidence, file=sys.stderr)
    raise SystemExit(exit_code)


if __name__ == "__main__":
    main()
