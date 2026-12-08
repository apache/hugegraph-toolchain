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

rotate_backups() {
    local current=$1 prefix=$2 format=$3 marker=${4:-} candidate i retained=1
    local LC_ALL=C
    local candidates=("$directory"/"$prefix"*)

    # Always retain the current attempt, independently of its wall-clock timestamp.
    for (( i=${#candidates[@]} - 1; i >= 0; i-- )); do
        candidate=${candidates[i]}
        [[ "$candidate" != "$current" && "${candidate##*/}" =~ $format ]] || continue
        [[ -d "$candidate" && ! -L "$candidate" ]] || continue
        if [[ -n "$marker" ]]; then
            [[ -O "$candidate" && -f "$candidate/$marker" &&
               ! -L "$candidate/$marker" && -O "$candidate/$marker" ]] || continue
        fi
        if [ "$retained" -lt "$keep" ]; then
            ((retained++))
        else
            rm -rf -- "$candidate" || return 1
        fi
    done
    return 0
}

record_failed_backup() {
    local LC_ALL=C
    local marker=.hugegraph-backup-failed prefix=.hugegraph-backup-failed-
    local format='^\.hugegraph-backup-failed-([0-9]{16})-[0-9]{10}$'
    local entries=("$directory"/"$prefix"*)
    local sequence=0 serial retained i
    # The lock serializes assignment. Occupied sequence names, even unmarked
    # ones, are never reused, and wall-clock changes cannot reorder failures.
    for (( i=${#entries[@]} - 1; i >= 0; i-- )); do
        if [[ "${entries[i]##*/}" =~ $format ]]; then
            sequence=$((10#${BASH_REMATCH[1]}))
            break
        fi
    done
    if (( sequence == 9999999999999999 )); then
        echo "Could not allocate a partial backup sequence in $directory" >&2
        return
    fi
    printf -v serial '%016d' "$((sequence + 1))"
    retained="$directory/$prefix$serial-$timestamp"
    if [[ -e "$retained" || -L "$retained" ]] || ! mv "$incomplete" "$retained"; then
        echo "Could not record partial backup retention in $directory" >&2
        return
    fi
    incomplete=$retained
    if ! : > "$incomplete/$marker" || ! rotate_backups "$incomplete" "$prefix" "$format" "$marker"; then
        echo "Could not apply partial backup retention in $directory" >&2
    fi
}

owned_lock_permissions() {
    local permissions listing=ls
    [[ -O "$1" ]] || return 1
    case "$platform" in
        Linux)
            # The ACL-aware GNU listing can be named gnuls on distributions using uutils.
            if [[ "$(LC_ALL=C ls --version 2>/dev/null)" != "ls (GNU coreutils)"* ]]; then
                listing=gnuls
                [[ "$(LC_ALL=C gnuls --version 2>/dev/null)" == "ls (GNU coreutils)"* ]] || return 1
            fi
            permissions=$(LC_ALL=C "$listing" -ld -- "$1" 2>/dev/null) || return 1
            permissions=${permissions%%[[:space:]]*}
            [[ "${permissions:10}" == '' || "${permissions:10}" == . ]] || return 1
            ;;
        Darwin)
            permissions=$(LC_ALL=C ls -lde "$1" 2>/dev/null) || return 1
            # An ACL can give another account write access despite the displayed mode.
            [[ "$permissions" != *$'\n'* ]] || return 1
            ;;
        *) return 1 ;;
    esac
    [[ "${permissions:0:10}" == $2 ]]
}

use_file_lock() {
    case "$1" in
        Linux)
            case "$(stat -f -c %T "$directory" 2>/dev/null)" in
                ext2/ext3|xfs|btrfs|tmpfs|overlayfs) return 0 ;;
            esac
            ;;
        Darwin) df -P -T apfs,hfs "$directory" >/dev/null 2>&1 && return 0 ;;
    esac
    return 1
}

select_file_lock_command() {
    if [[ "$1" == Linux ]] && command -v flock >/dev/null; then
        file_lock_command=(flock -n)
        return 0
    fi
    # Perl uses the same BSD lock on macOS, including versions whose lockf
    # does not accept a file descriptor.
    command -v perl >/dev/null &&
        perl -MConfig -e 'exit($Config{d_flock} eq "define" ? 0 : 1)' || return 1
    file_lock_command=(perl -MFcntl=:flock -e '
        open(my $lock, "<&=", $ARGV[0]) or die "Cannot open lock descriptor: $!\n";
        exit(flock($lock, LOCK_EX | LOCK_NB) ? 0 : 1);
    ' --)
}

acquire_file_lock() {
    # Readers of the backup directory must not be able to take the lock.
    if [[ ! -e "$lock" && ! -L "$lock" ]]; then
        ( umask 077; set -C; : > "$lock" ) 2>/dev/null || true
    fi
    # Both the launcher and its foreground JVM inherit the same locked descriptor.
    [[ -f "$lock" && ! -L "$lock" ]] && owned_lock_permissions "$lock" '-???------' &&
        exec 9<"$lock" && "${file_lock_command[@]}" 9
}

interrupt_backup() {
    if [[ "$lock_acquiring" != true && "$backup_running" != true ]]; then
        exit "${interrupt_status:-$1}"
    fi
    # Let the caller handle the result of mkdir or the foreground backup
    # before releasing the directory lock.
    interrupt_status=${interrupt_status:-$1}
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
platform=$(uname -s)
file_lock_command=()
lock_mode=${HUGEGRAPH_BACKUP_LOCK_MODE:-auto}
if [[ "$lock_mode" != auto && "$lock_mode" != directory ]]; then
    echo "HUGEGRAPH_BACKUP_LOCK_MODE must be auto or directory" >&2
    exit 1
fi
backup_running=false
lock_acquiring=true
interrupt_status=
trap 'interrupt_backup 129' HUP
trap 'interrupt_backup 130' INT
trap 'interrupt_backup 143' TERM
if [[ "$lock_mode" == auto ]] && owned_lock_permissions "$directory" 'd?wx?-??-?' &&
   use_file_lock "$platform" && select_file_lock_command "$platform"; then
    if ! acquire_file_lock; then
        echo "Cannot lock the scheduled backup directory: $directory" >&2
        exit "${interrupt_status:-1}"
    fi
elif mkdir "$lock"; then
    # Directory creation still serializes backups on filesystems without a verified
    # shared advisory lock protocol. Use the same path so the two modes cannot overlap.
    trap 'if [[ "$backup_running" == true ]]; then
              echo "Backup interrupted. Staging and lock were kept in $directory" >&2
          else
              rmdir "$lock"
          fi' EXIT
else
    echo "Cannot lock the scheduled backup directory: $directory" >&2
    exit "${interrupt_status:-1}"
fi
lock_acquiring=false
if [[ -n "$interrupt_status" ]]; then
    exit "$interrupt_status"
fi

timestamp=$(date +%y%m%d%H%M) || exit 1
backup="$directory/hugegraph-backup-$timestamp"
if [[ -e "$backup" || -L "$backup" ]]; then
    echo "Backup already exists: $backup" >&2
    exit 1
fi
backup_args=("${args[@]:0:directory_index}")
if ! has_log_option "${backup_args[@]}"; then
    log_directory="$directory/.hugegraph-backup-logs"
    if [[ -L "$log_directory" ]] || ! mkdir -p "$log_directory"; then
        echo "Cannot use scheduled backup log directory: $log_directory" >&2
        exit 1
    fi
    backup_args+=(--log "$log_directory")
fi
incomplete=$(mktemp -d "$directory/.hugegraph-backup-$timestamp.partial.XXXXXX") || exit 1
staging="$incomplete/data"
if ! mkdir "$staging"; then
    rmdir "$incomplete"
    exit 1
fi
backup_running=true
if [[ -z "$interrupt_status" ]]; then
    bash "$BIN/hugegraph" "${backup_args[@]}" "$directory_option" "$staging/"
    status=$?
fi
backup_running=false
if [[ -n "$interrupt_status" ]]; then
    echo "Backup interrupted. Partial files remain in $incomplete" >&2
    exit "$interrupt_status"
fi
if (( status != 0 )); then
    # Signal exits stay outside automatic retention. The Java CLI reports its
    # normal error as -1, which the shell observes as 255.
    if (( status < 128 || status == 255 )); then
        record_failed_backup
    fi
    echo "Backup failed. Partial files remain in $incomplete" >&2
    exit "$status"
fi
# Backup of all types creates schema files even when the graph has no data.
if ! has_backup_output "$staging"; then
    record_failed_backup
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
rotate_backups "$backup" 'hugegraph-backup-' '^hugegraph-backup-[0-9]{10}$'
