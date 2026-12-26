#!/bin/sh
# Licensed to the Apache Software Foundation (ASF) under one or more contributor license agreements.
# See the NOTICE file distributed with this work for additional information regarding copyright ownership.
# The ASF licenses this file to You under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License. You may obtain a copy of the License at
# http://www.apache.org/licenses/LICENSE-2.0
# Unless required by applicable law or agreed to in writing, software distributed under the License is
# distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and limitations under the License.

# npm links the public command into a local or global bin directory. Resolve
# that link before locating the controller in the portable package.
entry=$0
while [ -L "$entry" ]; do
    link=$(command -p readlink "$entry") || exit 6
    case $link in
        /*) entry=$link ;;
        *) entry=$(command -p dirname "$entry")/$link ;;
    esac
done
dist=$(command -p dirname "$entry") || exit 6
# Keep the Node executable selected by PATH for the remaining adapters.
# Native discovery and state reads only need the controller.
unset HGBENCH_NPM_NODE HGBENCH_LAUNCHER_NODE_VERSION
if runtime_path=$(command -v node); then
    case $runtime_path in
        /*) ;;
        *) runtime_path=$PWD/$runtime_path ;;
    esac
    export HGBENCH_NODE="$runtime_path" HGBENCH_NPM_NODE="$runtime_path"
fi
case $(command -p uname -sm) in
    "Darwin arm64") platform=darwin-arm64 ;;
    "Darwin x86_64") platform=darwin-x64 ;;
    "Linux aarch64"|"Linux arm64") platform=linux-arm64 ;;
    "Linux x86_64") platform=linux-x64 ;;
    *) exec node "$dist/cli.js" "$@" ;;
esac
exec "$dist/native/$platform/hgbench" "$@"
