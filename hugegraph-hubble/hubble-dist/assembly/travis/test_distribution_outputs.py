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
"""Exercise Hubble's Maven clean, packaging cleanup and UI copy with disposable files."""

import argparse
import copy
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import xml.etree.ElementTree as ET


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--maven-repo", type=Path, required=True)
    parser.add_argument("--staged-release", type=Path,
                        help="Verify the actual assembly directory before starting Hubble")
    args = parser.parse_args()
    source = Path(__file__).resolve().parents[2] / "pom.xml"
    if args.staged_release:
        generated_dirs, metadata = staged_payload(args.staged_release)
    else:
        generated_dirs = {"bin", "conf", "lib", "ui", "licenses"}
        metadata = {"LICENSE", "NOTICE", "README.md"}
    # This generated file is present only in candidate SDK distributions.
    metadata.add("candidate-sdk-manifest.json")
    test_maven_clean(source, args.maven_repo, generated_dirs, metadata)
    test_packaging_outputs(source, args.maven_repo, generated_dirs, metadata)


def staged_payload(release):
    output = release.parent / "target" / (release.name + ".tar.gz")
    staged = {path.name: path.is_dir() for path in release.iterdir()}
    archived = {}
    with tarfile.open(output) as archive:
        for member in archive:
            parent, _, name = member.name.partition("/")
            if parent == release.name and name and "/" not in name:
                archived[name] = member.isdir()
    assert staged == archived, ("Staged distribution differs from archive",
                                "missing", sorted(staged.keys() - archived.keys()),
                                "extra", sorted(archived.keys() - staged.keys()),
                                "changed type", sorted(name for name in staged.keys() & archived.keys()
                                                       if staged[name] != archived[name]))
    print("Staged distribution and archive agree on top-level files and directories.")
    return ({name for name, is_directory in staged.items() if is_directory},
            {name for name, is_directory in staged.items() if not is_directory})


def test_maven_clean(source, maven_repo, generated_dirs, metadata):
    repository = source.parents[2]
    relative_poms = (
        "pom.xml", "hugegraph-hubble/pom.xml", "hugegraph-hubble/hubble-be/pom.xml",
        "hugegraph-hubble/hubble-dist/pom.xml",
    )
    namespace = {"m": "http://maven.apache.org/POM/4.0.0"}
    version = ET.parse(repository / "pom.xml").findtext(
        "m:properties/m:revision", namespaces=namespace)
    with tempfile.TemporaryDirectory(prefix="hubble-maven-clean-") as directory:
        base = Path(directory)
        for name in relative_poms:
            target = base / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(repository / name, target)

        hubble = base / "hugegraph-hubble"
        release = hubble / ("apache-hugegraph-hubble-" + version)
        preserved = {
            release / "data/hubble-v2.mv.db": b"existing local H2 database",
            release / "upload-files/graph/input.csv": b"uploaded graph data",
            release / "custom-uploads/active.csv": b"nondefault upload directory",
            release / "logs/hugegraph-hubble.log": b"runtime log",
            release / "backups/metadata.zip": b"operator backup",
            hubble / "separate-install/data/hubble-v2.mv.db": b"separate installation",
        }
        generated = {f"{name}/old-subdirectory/removed-file" for name in generated_dirs} | metadata
        stale = [release / name for name in generated]
        stale.extend((
            hubble / (release.name + ".tar.gz"),
            hubble / "target" / (release.name + ".tar.gz"),
            hubble / "hubble-dist/target/generated-artifact",
        ))
        for path, content in preserved.items():
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(content)
        for path in stale:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(b"stale build output")
        external = base / "external-logs"
        external.mkdir()
        (external / "release.log").write_bytes(b"external data")
        (release / "lib/linked").symlink_to(external, target_is_directory=True)

        command = ["mvn", "-B", "-f", str(hubble / "pom.xml"),
                   "-Dmaven.repo.local=" + str(maven_repo), "-ntp", "clean"]
        for repetition in range(2):
            result = subprocess.run(command, capture_output=True, text=True, check=False)
            if result.returncode:
                raise RuntimeError(result.stdout + result.stderr)
            for path, content in preserved.items():
                assert path.is_file(), (repetition, "Maven clean removed runtime data", path)
                assert path.read_bytes() == content, (repetition, path)
            for path in stale:
                assert not path.exists(), (repetition, "Stale build output remains", path)
            assert (external / "release.log").read_bytes() == b"external data", repetition
        print("Real Maven reactor clean removes generated files and preserves runtime data.")

        # Simulate assembly recreating its generated files, then run the same
        # archiver Maven calls. Use unrelated files to model existing user data.
        link = release / "lib/linked"
        link.unlink(missing_ok=True)
        for name in generated:
            path = release / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(b"fresh release output")
        output = hubble / "target" / (release.name + ".tar.gz")
        archiver = source.parent / "assembly/travis/archive-hubble.sh"
        subprocess.run(["bash", str(archiver), str(release), str(output)], check=True)
        with tarfile.open(output) as archive:
            actual = {name.removeprefix(release.name + "/") for name in archive.getnames()}
            assert set(generated) <= actual
            assert actual.isdisjoint(str(path.relative_to(release)) for path in preserved
                                     if path.is_relative_to(release))
        assert all(path.read_bytes() == content for path, content in preserved.items())
        print("Real archive retains generated entries and excludes custom runtime paths and backups.")


def test_packaging_outputs(source, maven_repo, generated_dirs, metadata):
    namespace = {"m": "http://maven.apache.org/POM/4.0.0"}
    tree = ET.parse(source)
    execution = next(element for element in tree.findall(".//m:execution", namespace)
                     if element.findtext("m:id", namespaces=namespace) == "clear-old-distribution-outputs")
    execution = copy.deepcopy(execution)
    for element in execution.iter():
        element.tag = element.tag.rsplit("}", 1)[-1]
    archive = next(element for element in tree.findall(".//m:execution", namespace)
                   if element.findtext("m:id", namespaces=namespace) == "archive-and-audit-hubble")
    ui_copy = copy.deepcopy(archive.find("m:configuration/m:target/m:copy", namespace))
    for element in ui_copy.iter():
        element.tag = element.tag.rsplit("}", 1)[-1]
    with tempfile.TemporaryDirectory(prefix="hubble-release-cleanup-") as directory:
        base = Path(directory)
        release = base / "release"
        for name in generated_dirs:
            output = release / name / "old-subdirectory"
            output.mkdir(parents=True)
            (output / "removed-file").write_text("stale generated content")
        for name in metadata:
            (release / name).write_text("old release metadata")
        protected = {"data/metadata.mv.db": b"database bytes", "logs/hubble.log": b"runtime log",
                     "upload-files/input.csv": b"source data", "operator-notes.md": b"operator notes"}
        for name, contents in protected.items():
            file = release / name
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_bytes(contents)
        frontend = base / "hubble-fe"
        assets = {"index.html": b"<html>diagnostic build</html>", "assets/app.js": b"application code"}
        source_maps = {"app.js.map": b"root source map", "assets/app.js.map": b"nested source map"}
        for name, contents in {**assets, **source_maps}.items():
            file = frontend / "build" / name
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_bytes(contents)
        project = ET.Element("project")
        for name, value in (("modelVersion", "4.0.0"), ("groupId", "hubble.build.fixture"),
                            ("artifactId", "release-cleanup"), ("version", "1")):
            ET.SubElement(project, name).text = value
        properties = ET.SubElement(project, "properties")
        ET.SubElement(properties, "top.level.dir").text = str(base)
        ET.SubElement(properties, "final.name").text = "release"
        ET.SubElement(properties, "hubble-fe.dir").text = str(frontend)
        plugin = ET.SubElement(ET.SubElement(ET.SubElement(project, "build"), "plugins"), "plugin")
        for name, value in (("groupId", "org.apache.maven.plugins"), ("artifactId", "maven-antrun-plugin"),
                            ("version", "1.8")):
            ET.SubElement(plugin, name).text = value
        executions = ET.SubElement(plugin, "executions")
        executions.append(execution)
        copy_execution = ET.SubElement(executions, "execution")
        ET.SubElement(copy_execution, "id").text = "copy-diagnostic-ui"
        ET.SubElement(ET.SubElement(copy_execution, "goals"), "goal").text = "run"
        ET.SubElement(ET.SubElement(copy_execution, "configuration"), "target").append(ui_copy)
        pom = base / "pom.xml"
        ET.ElementTree(project).write(pom, encoding="utf-8", xml_declaration=True)
        command = ["mvn", "-o", "-f", str(pom), "-Dmaven.repo.local=" + str(maven_repo),
                   "org.apache.maven.plugins:maven-antrun-plugin:1.8:run@clear-old-distribution-outputs", "-ntp"]
        for repetition in range(2):
            result = subprocess.run(command, capture_output=True, text=True)
            if result.returncode:
                raise RuntimeError(result.stdout + result.stderr)
            stale = sorted(name for name in generated_dirs | metadata if (release / name).exists())
            assert not stale, (repetition, "Stale assembly output remains", stale)
            assert all((release / name).read_bytes() == contents for name, contents in protected.items()), repetition
        print("Real Ant cleanup is idempotent; stale generated files removed, database/logs/uploads/notes preserved.")
        command[-2] = "org.apache.maven.plugins:maven-antrun-plugin:1.8:run@copy-diagnostic-ui"
        result = subprocess.run(command, capture_output=True, text=True)
        if result.returncode:
            raise RuntimeError(result.stdout + result.stderr)
        assert all((release / "ui" / name).read_bytes() == contents for name, contents in assets.items())
        assert not list((release / "ui").rglob("*.map")), "Diagnostic source maps leaked into the release UI"
        assert all((frontend / "build" / name).read_bytes() == contents for name, contents in source_maps.items())
        print("Real Ant UI copy retains runtime assets, excludes source maps, and preserves diagnostic build maps.")


if __name__ == "__main__":
    main()
