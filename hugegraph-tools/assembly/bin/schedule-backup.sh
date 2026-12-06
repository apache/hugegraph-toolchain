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
        DIR="$( cd -P "$( dirname "$SOURCE" )" && pwd )"
        SOURCE="$(readlink "$SOURCE")"
        [[ $SOURCE != /* ]] && SOURCE="$DIR/$SOURCE"
    done
    echo "$( cd -P "$( dirname "$SOURCE" )" && pwd )"
}

BIN=$(abs_path)
TOP=$(dirname "$BIN")
# Keep each value separate through Bash, cron's percent processing, and its shell.
cron_quote() {
    local value=$1 quoted="'" byte i
    for (( i=0; i < ${#value}; i++ )); do
        byte=${value:i:1}
        case "$byte" in
            "'") quoted+="'\\''" ;;
            '%') quoted+="'\\%'" ;;
            # Apple cron consumes a backslash that precedes another backslash.
            '\') quoted+="''\\''" ;;
            *) quoted+="$byte" ;;
        esac
    done
    printf "%s'" "$quoted"
}

forward_default() {
    local option=$1 value=$2 i
    [[ -n "$value" ]] || return 0
    for (( i=0; i < ${#forwarded[@]}; i+=2 )); do
        [[ "${forwarded[i]}" != "$option" ]] || return 0
    done
    forwarded+=("$option" "$value")
}

forwarded=()
graph=${HUGEGRAPH_GRAPH:-hugegraph}
directory=''
keep=3
interval=(0 0 '*' '*' '*')
while (( $# > 0 )); do
    if (( $# < 2 )); then
        echo "Schedule-backup options require a value" >&2
        exit 1
    fi
    case "$1" in
        --password)
            echo "Configure HUGEGRAPH_PASSWORD in the HugeGraph launcher environment at runtime" >&2
            exit 1
            ;;
        --trust-store-password)
            echo "Configure the trust-store password in the HugeGraph launcher environment at runtime" >&2
            exit 1
            ;;
        --url|--graph|--user|--timeout|--trust-store-file|--throw-mode)
            forwarded+=("$1" "$2")
            if [[ "$1" == --graph ]]; then
                graph=$2
            fi
            ;;
        --interval)
            if [[ "$2" == *$'\n'* || "$2" == *$'\r'* ]]; then
                echo "Expected a five-field cron interval" >&2
                exit 1
            fi
            IFS=$' \t' read -r -a interval <<< "${2//\\/}"
            if (( ${#interval[@]} == 1 && $# >= 6 )); then
                interval+=("${3//\\/}" "${4//\\/}" "${5//\\/}" "${6//\\/}")
                shift 4
            fi
            ;;
        --backup-num) keep=$2 ;;
        --directory|-d) directory=$2 ;;
        *)
            echo "Invalid schedule-backup option" >&2
            exit 1
            ;;
    esac
    shift 2
done

if [[ -z "$directory" ]]; then
    echo "Must provide backup directory" >&2
    exit 1
fi
if [[ ! "$keep" =~ ^[0-9]+$ ]] || ! [ "$keep" -gt 0 ] 2>/dev/null; then
    echo "Number of backups must be positive" >&2
    exit 1
fi
case "$graph" in
    ''|.|..|*/*)
        echo "Graph name must be a single directory component" >&2
        exit 1
        ;;
esac
if (( ${#interval[@]} != 5 )); then
    echo "Expected a five-field cron interval" >&2
    exit 1
fi
for field in "${interval[@]}"; do
    if [[ ! "$field" =~ ^[[:alnum:]*][[:alnum:]*/,-]*$ ]]; then
        echo "Invalid cron interval field" >&2
        exit 1
    fi
done

[[ "$directory" == /* ]] || directory="$TOP/$directory"
graph_dir="${directory%/}/$graph"
forward_default --url "$HUGEGRAPH_URL"
forward_default --graph "$graph"
forward_default --user "$HUGEGRAPH_USERNAME"
forward_default --timeout "$HUGEGRAPH_TIMEOUT"
forward_default --trust-store-file "$HUGEGRAPH_TRUST_STORE_FILE"

command=(env "JAVA_HOME=${JAVA_HOME:-}" bash "$BIN/backup.sh" "${forwarded[@]}"
         backup -t all -d "$graph_dir" --backup-num "$keep")
job="${interval[*]}"
for arg in "${command[@]}"; do
    if [[ "$arg" == *$'\n'* || "$arg" == *$'\r'* ]]; then
        echo "Scheduled backup arguments cannot contain a line break" >&2
        exit 1
    fi
    job+=" $(cron_quote "$arg")"
done

if ! mkdir "$graph_dir"; then
    echo "Failed to create scheduled backup directory: $graph_dir" >&2
    exit 1
fi
. "$BIN/util.sh"
crontab_append "$job"
status=$?
if (( status != 0 )); then
    rmdir "$graph_dir"
else
    if [[ -n "$HUGEGRAPH_PASSWORD" ]]; then
        echo "Scheduled backups read the account password from the launcher environment at runtime." >&2
    fi
    if [[ -n "$HUGEGRAPH_TRUST_STORE_PASSWORD" ]]; then
        echo "Scheduled backups read the trust-store password from the launcher environment at runtime." >&2
    fi
fi
exit "$status"
