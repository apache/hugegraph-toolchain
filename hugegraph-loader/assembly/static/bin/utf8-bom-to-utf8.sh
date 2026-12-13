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

probe_in_place_syntax() (
    # In-place editing already needs write access in the input directory.
    probe_dir=$(mktemp -d "${TMPDIR:-/tmp}/hugegraph-bom.XXXXXX" 2>/dev/null ||
                mktemp -d "$1/.hugegraph-bom.XXXXXX") || exit 1
    trap 'rm -rf -- "$probe_dir"' EXIT

    # Some BSD variants require a separate suffix; others take an optional
    # attached suffix. Probe only our private files, never the input files.
    for style in separate optional; do
        flags=(-i)
        if [[ "$style" == separate ]]; then
            flags+=('')
        fi
        probe="$probe_dir/$style"
        printf 'before\n' > "$probe" || exit 1
        if LC_ALL=C sed "${flags[@]}" -e 's/^before$/after/' "$probe" >/dev/null 2>&1 &&
                [[ $(<"$probe") == after ]]; then
            created=("$probe"*)
            if [[ ${#created[@]} -eq 1 ]]; then
                printf '%s\n' "$style"
                exit 0
            fi
        fi
    done
    exit 1
)

convert_files() {
    local in_place=(-i)
    local pending=()
    local file prefix prefix_status syntax
    local failed=0

    # An in-place edit can replace an inode even when the file content is unchanged.
    for file in "$@"; do
        prefix=
        prefix_status=2
        {
            prefix_status=0
            # Stop at NUL so it cannot be discarded from a binary prefix.
            LC_ALL=C IFS= read -r -d '' -n 3 prefix || prefix_status=$?
        } < "$file"
        case "$prefix_status" in
            0)
                if [[ "$prefix" == $'\xef\xbb\xbf' ]]; then
                    pending+=("$file")
                fi
                ;;
            1)
                # read returns 1 for both a short file and a read error.
                if ! prefix=$(LC_ALL=C od -An -N 3 -t x1 "$file"); then
                    failed=1
                elif [[ ${prefix//[[:space:]]/} == efbbbf ]]; then
                    pending+=("$file")
                fi
                ;;
            *) failed=1 ;;
        esac
    done
    if [[ ${#pending[@]} -eq 0 ]]; then
        return "$failed"
    fi

    if ! sed --version >/dev/null 2>&1; then
        file=${pending[0]}
        syntax=$(probe_in_place_syntax "${file%/*}") || {
            echo "Could not determine sed in-place syntax" >&2
            return 1
        }
        if [[ "$syntax" == separate ]]; then
            in_place+=('')
        fi
    fi
    LC_ALL=C sed "${in_place[@]}" -e $'1s/^\xef\xbb\xbf//' "${pending[@]}" || return 1
    return "$failed"
}

export -f probe_in_place_syntax convert_files
# Detect the in-place syntax only when a file in the batch starts with a BOM.
if ! find "$path" -type f -exec "$BASH" -c 'convert_files "$@"' bash {} +; then
    exit 1
fi
echo "Conversion completed"
