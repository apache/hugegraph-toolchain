#!/bin/bash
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
function abs_path() {
    SOURCE="${BASH_SOURCE[0]}"
    while [ -h "$SOURCE" ]; do
        DIR="$(cd -P "$(dirname "$SOURCE")" && pwd)"
        SOURCE="$(readlink "$SOURCE")"
        [[ $SOURCE != /* ]] && SOURCE="$DIR/$SOURCE"
    done
    echo "$(cd -P "$(dirname "$SOURCE")" && pwd)"
}

has_log_option() {
    local i
    for (( i=1; i <= $#; i++ )); do
        case "${!i}" in
            -l|--log|-l=*|--log=*) return 0 ;;
            --url|--graph|--user|--password|--timeout|--trust-store-file|--trust-store-password|--throw-mode|\
            -t|--huge-types|-s|--split-size|--format|--compress|--label|--all-properties|--properties|\
            -T|--thread-num|--retry)
                ((i++))
                ;;
        esac
    done
    return 1
}

has_backup_output() {
    local output
    for output in "$1"/*; do
        if [[ -f "$output" && ! -L "$output" && -s "$output" ]]; then
            return 0
        fi
    done
    return 1
}

BIN=$(abs_path)
cd "$BIN" || exit 1

if (( $# < 5 )); then
    echo "Expected backup arguments followed by --directory PATH --backup-num COUNT" >&2
    exit 1
fi

args=("$@")
directory_index=$(($# - 4))
directory_option=${args[directory_index]}
directory=${args[directory_index + 1]}
keep_option=${args[directory_index + 2]}
keep=${args[directory_index + 3]}
if [[ "$directory_option" != -d && "$directory_option" != --directory ]] ||
   [[ -z "$directory" || "$keep_option" != --backup-num ]] ||
   [[ ! "$keep" =~ ^[0-9]+$ ]] || ! [ "$keep" -gt 0 ] 2>/dev/null; then
    echo "Expected --directory PATH and a positive --backup-num COUNT" >&2
    exit 1
fi
directory=$(cd -- "$directory" && pwd -P) || exit 1
lock="$directory/.hugegraph-backup.lock"
if ! mkdir "$lock"; then
    echo "Cannot lock the scheduled backup directory: $directory" >&2
    exit 1
fi
trap 'rmdir "$lock"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

timestamp=$(date +%y%m%d%H%M) || exit 1
backup="$directory/hugegraph-backup-$timestamp"
if [[ -e "$backup" || -L "$backup" ]]; then
    echo "Backup already exists: $backup" >&2
    exit 1
fi
incomplete=$(mktemp -d "$directory/.hugegraph-backup-$timestamp.partial.XXXXXX") || exit 1
staging="$incomplete/data"
mkdir "$staging" || exit 1
backup_args=("${args[@]:0:directory_index}")
if ! has_log_option "${backup_args[@]}"; then
    log_directory="$directory/.hugegraph-backup-logs"
    if [[ -L "$log_directory" ]] || ! mkdir -p "$log_directory"; then
        echo "Cannot use scheduled backup log directory: $log_directory" >&2
        exit 1
    fi
    backup_args+=(--log "$log_directory")
fi
bash "$BIN/hugegraph" "${backup_args[@]}" "$directory_option" "$staging/"
status=$?
if (( status != 0 )); then
    echo "Backup failed. Partial files remain in $incomplete" >&2
    exit "$status"
fi
# Backup of all types creates schema files even when the graph has no data.
if ! has_backup_output "$staging"; then
    echo "Backup produced no data files. Existing backups were kept." >&2
    exit 1
fi
if [[ -e "$backup" || -L "$backup" ]]; then
    echo "Backup already exists: $backup" >&2
    exit 1
fi
mv "$staging" "$backup" || exit 1
rmdir "$incomplete" || exit 1

# Only rotate completed directories that match the backup timestamp format.
export LC_ALL=C
shopt -s nullglob
backups=("$directory"/hugegraph-backup-*)
retained=0
for (( i=${#backups[@]} - 1; i >= 0; i-- )); do
    candidate=${backups[i]}
    [[ "${candidate##*/}" =~ ^hugegraph-backup-[0-9]{10}$ ]] || continue
    [[ -d "$candidate" && ! -L "$candidate" ]] || continue
    if [ "$retained" -lt "$keep" ]; then
        ((retained++))
    else
        rm -rf -- "$candidate" || exit 1
    fi
done
exit 0
