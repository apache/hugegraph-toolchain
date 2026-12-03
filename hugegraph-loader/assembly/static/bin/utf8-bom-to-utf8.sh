#!/usr/bin/env bash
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
if [[ -z "$1" ]]; then
    echo "Usage：$0 [folder | file]"
    echo "Convert UTF-8 encoded files to UTF-8 without BOM format"
    exit 1
fi

case "$1" in
    /*) path=$1 ;;
    *) path="./$1" ;;
esac

# BSD sed requires an explicit empty backup suffix. GNU sed does not.
if sed --version >/dev/null 2>&1; then
    in_place=(-i)
else
    in_place=(-i '')
fi

if ! find "$path" -type f -exec env LC_ALL=C sed "${in_place[@]}" -e $'1s/^\xef\xbb\xbf//' {} +; then
    exit 1
fi
echo "Conversion completed"
