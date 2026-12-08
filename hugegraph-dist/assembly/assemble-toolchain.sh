#!/bin/bash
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

set -euo pipefail

release_name=$1
version=$2
repository=$3
validation_mode=$4
sdk_version=$5
root=$(cd "$(dirname "$0")/../.." && pwd)
target="$root/target"

mkdir -p "$target"
stage=$(mktemp -d "$target/.toolchain-stage.XXXXXX")
trap 'rm -rf "$stage"' EXIT
release="$stage/$release_name"
mkdir "$release"

# The audited module archive excludes runtime data in the source installation.
hubble="apache-hugegraph-hubble-$version"
tar -xzpf "$root/hugegraph-hubble/target/$hubble.tar.gz" -C "$release" "$hubble"
for module in loader tools; do
    cp -Rp "$root/hugegraph-$module/apache-hugegraph-$module-$version" "$release/"
done
for module in hubble loader tools; do
    python3 "$root/hugegraph-client/assembly/travis/verify_candidate_image_sdk.py" \
        "$repository" --mode "$validation_mode" --version "$sdk_version" \
        --distribution "$release/apache-hugegraph-$module-$version" --module "$module"
done
cp -R "$root/hugegraph-dist/release-docs/"* "$release/"
if [[ -f "$repository/candidate-sdk-manifest.json" ]]; then
    cp "$repository/candidate-sdk-manifest.json" "$release/"
fi

archive="$target/$release_name.tar.gz"
COPYFILE_DISABLE=1 tar -czf "$stage/$release_name.tar.gz" -C "$stage" "./$release_name"
mv -f "$stage/$release_name.tar.gz" "$archive"
if command -v md5sum >/dev/null; then
    md5sum "$archive"
fi
echo "hugegraph-toolchain tar.gz available at: $archive"
