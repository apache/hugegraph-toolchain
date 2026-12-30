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
"""Record a completed local Tools backup at the source and check its copy before restore."""

import argparse
import hashlib
import json
from pathlib import Path


def inventory(directory):
    files = {}
    for path in sorted(directory.iterdir()):
        if path.is_symlink() or not path.is_file() or path.name == ".hugegraph-backup":
            raise ValueError(f"Expected a completed backup with regular files only, found {path}")
        digest = hashlib.sha256()
        size = 0
        with path.open("rb") as stream:
            for chunk in iter(lambda: stream.read(1024 * 1024), b""):
                size += len(chunk)
                digest.update(chunk)
        files[path.name] = [size, digest.hexdigest()]
    return files


def unique_entries(pairs):
    entries = dict(pairs)
    if len(entries) != len(pairs):
        raise ValueError("Duplicate file name in inventory")
    return entries


def check(directory, manifest, allow_empty=False):
    expected = json.loads(manifest.read_text(encoding="utf-8"), object_pairs_hook=unique_entries)
    if not isinstance(expected, dict):
        raise ValueError("Expected a file inventory object")
    if not expected and not allow_empty:
        raise ValueError("Expected a nonempty file inventory")
    for name, entry in expected.items():
        if (not isinstance(entry, list) or len(entry) != 2 or type(entry[0]) is not int or
                entry[0] < 0 or not isinstance(entry[1], str)):
            raise ValueError(f"Invalid inventory entry: {name}")
    actual = inventory(directory)
    errors = []
    for name in sorted(expected.keys() | actual.keys()):
        if name not in actual:
            errors.append(f"Missing: {name}")
        elif name not in expected:
            errors.append(f"Unexpected: {name}")
        elif expected[name] != actual[name]:
            errors.append(f"Changed: {name}")
    if errors:
        raise ValueError("\n".join(errors))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=["record", "check"])
    parser.add_argument("directory", type=Path)
    parser.add_argument("manifest", type=Path)
    parser.add_argument("--allow-empty", action="store_true",
                        help="allow an empty inventory for a confirmed zero-record backup")
    args = parser.parse_args()
    try:
        if args.action == "record":
            if args.directory.resolve() in args.manifest.resolve().parents:
                raise ValueError("Keep the inventory outside the backup directory")
            files = inventory(args.directory)
            if not files and not args.allow_empty:
                raise ValueError(f"No files in {args.directory}")
            with args.manifest.open("x", encoding="utf-8") as stream:
                json.dump(files, stream, indent=2)
                stream.write("\n")
        else:
            check(args.directory, args.manifest, allow_empty=args.allow_empty)
    except (OSError, ValueError) as error:
        parser.exit(1, f"{error}\n")


if __name__ == "__main__":
    main()
