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

SERVER_CONFIG_DIR=$(cd "$(dirname "$0")" && pwd)
source "$(cd "$SERVER_CONFIG_DIR/../../../../.." && pwd)/hugegraph-client/assembly/travis/service-wait.sh"
SERVER_PARENT_DIR="hugegraph-server2"

mkdir "${SERVER_PARENT_DIR}"
ARCHIVES=(apache-hugegraph-*.tar.gz)
[[ ${#ARCHIVES[@]} -eq 1 && -f "${ARCHIVES[0]}" ]]
TAR=${ARCHIVES[0]}
tar -zxvf "$TAR" -C "${SERVER_PARENT_DIR}" >/dev/null 2>&1

# Official releases wrap Server alongside PD/Store; candidate archives do not.
# Remove macOS sidecars before graph configuration discovery, as Client CI does.
find "$SERVER_PARENT_DIR" -type f -name '._*' -delete
SERVER_DIRS=()
for dir in "$SERVER_PARENT_DIR"/apache-hugegraph-*/ "$SERVER_PARENT_DIR"/apache-hugegraph-*/*/; do
    if [[ -f "$dir/conf/graphs/hugegraph.properties" &&
          -f "$dir/conf/rest-server.properties" &&
          -f "$dir/conf/gremlin-server.yaml" &&
          -x "$dir/bin/init-store.sh" && -x "$dir/bin/start-hugegraph.sh" ]]; then
        SERVER_DIRS+=("$dir")
    fi
done
if [[ ${#SERVER_DIRS[@]} -ne 1 ]]; then
    printf 'Expected exactly one runnable server distribution, found %s\n' "${#SERVER_DIRS[@]}" >&2
    exit 1
fi
SERVER_DIR=${SERVER_DIRS[0]}
echo "$SERVER_DIR"

python3 "${SERVER_CONFIG_DIR}/../configure_gremlin_fixture.py" \
        "${SERVER_DIR}" "${SERVER_CONFIG_DIR}/gremlin-server.yaml" \
        --json-output "${SERVER_PARENT_DIR}/fixture-serializers.json"
cp "${SERVER_CONFIG_DIR}"/rest-server.properties "${SERVER_DIR}"/conf
cp "${SERVER_CONFIG_DIR}"/graphs/hugegraph3.properties "${SERVER_DIR}"/conf/graphs

cd "${SERVER_DIR}" && pwd

echo -e "pa" | bin/init-store.sh || exit 1
# Bootstrap the schema before enabling the auth proxy required by Gremlin authentication.
sed -i.bak 's|^gremlin[.]graph=org[.]apache[.]hugegraph[.]HugeFactory$|gremlin.graph=org.apache.hugegraph.auth.HugeFactoryAuthProxy|' \
    conf/graphs/hugegraph.properties
bin/start-hugegraph.sh || exit 1

fixture_wait http://127.0.0.1:8081
