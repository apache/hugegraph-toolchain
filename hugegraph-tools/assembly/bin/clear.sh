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
INSTALL_PATH=""

function print_usage() {
    echo "USAGE: $0 -p {install-path}"
    echo "eg   : $0 -p ."
}

while getopts "p:" arg; do
    case ${arg} in
        p) INSTALL_PATH="$OPTARG" ;;
        ?) print_usage && exit 1 ;;
    esac
done

if [ "$INSTALL_PATH" = "" ]; then
    print_usage
    exit 1
fi

# Check path exist
if [ ! -d "${INSTALL_PATH}" ]; then
    echo "Package storage directory '${INSTALL_PATH}' doesn't exist"
    exit 1
fi
# Check for write permission
if [ ! -w "${INSTALL_PATH}" ]; then
    echo "No write permission on directory '${INSTALL_PATH}'"
    exit 1
fi

function resolve_install_path() {
    # The marker keeps command substitution from stripping newlines from $PWD.
    CDPATH= cd "$@" >/dev/null && printf '%s.' "$PWD"
}

function resolve_directory_alias() {
    local alias_path=$1 resolved
    if resolve_install_path -P -- "$alias_path" 2>/dev/null; then
        return 0
    fi
    # Canonicalize the final directory without entering it, where readlink supports it.
    resolved="$(readlink -f "$alias_path" 2>/dev/null && printf '.')" || return 1
    [[ "$resolved" == /*$'\n.' ]] || return 1
    resolved="${resolved%$'\n.'}"
    [[ -d "$resolved" && "$resolved" -ef "$alias_path" ]] || return 1
    printf '%s.' "$resolved"
}

# Bash treats a lone '-' as OLDPWD even after '--'.
if [[ "$INSTALL_PATH" == '-' ]]; then
    INSTALL_PATH=./-
fi
INSTALL_PATH="$(resolve_install_path -- "$INSTALL_PATH")" || exit 1
INSTALL_PATH="${INSTALL_PATH%.}"
PHYSICAL_INSTALL_PATH="$(resolve_install_path -P -- "$INSTALL_PATH")" || exit 1
PHYSICAL_INSTALL_PATH="${PHYSICAL_INSTALL_PATH%.}"

function abs_path() {
    SOURCE="${BASH_SOURCE[0]}"
    while [ -h "$SOURCE" ]; do
        DIR="$(cd -P "$(dirname "$SOURCE")" && pwd)"
        SOURCE="$(readlink "$SOURCE")"
        [[ $SOURCE != /* ]] && SOURCE="$DIR/$SOURCE"
    done
    echo "$(cd -P "$(dirname "$SOURCE")" && pwd)"
}

BIN=$(abs_path)
. "${BIN}"/util.sh || exit 1

cd "${BIN}" || exit 1

function is_system_sudo() {
    local executable="/proc/$1/exe"
    [[ "$executable" -ef /usr/bin/sudo || "$executable" -ef /bin/sudo ]]
}

function invoking_sudo_pids() {
    local child=$$ parent key value
    # sudo may create a monitor. Follow only the consecutive, verified sudo parents.
    # If the OS does not expose their executable and parent, keep scanning their arguments.
    while [[ -r "/proc/$child/status" ]]; do
        parent=
        while IFS=$' \t' read -r key value; do
            if [[ "$key" == PPid: ]]; then
                parent=$value
                break
            fi
        done 2>/dev/null < "/proc/$child/status"
        [[ "$parent" =~ ^[1-9][0-9]*$ ]] && is_system_sudo "$parent" || break
        printf '%s ' "$parent"
        child=$parent
    done
}

function inspect_processes() {
    local snapshot row pid arguments sudo_pids saw_self=false
    local row_pattern='^[[:blank:]]*(0|[1-9][0-9]*)[[:blank:]]+([^[:blank:]].*)$'

    # Replace the subshell with ps, whose arguments do not include any candidate path.
    if ! snapshot=$(exec ps -Aww -o pid= -o args=); then
        echo "Failed to read the process list. Clearing aborted." >&2
        exit 1
    fi
    sudo_pids=$(invoking_sudo_pids)
    # Keep trailing spaces that may belong to an installation path in the final argument.
    while IFS= read -r row; do
        if [[ ! "$row" =~ $row_pattern ]]; then
            echo "Invalid process list. Clearing aborted." >&2
            exit 1
        fi
        pid=${BASH_REMATCH[1]}
        arguments=${BASH_REMATCH[2]}
        if [[ "$pid" == "$$" ]]; then
            saw_self=true
        elif [[ " $sudo_pids" == *" $pid "* ]] && is_system_sudo "$pid"; then
            continue
        else
            process_commands+=("$arguments")
        fi
    done <<< "$snapshot"
    if [[ "$saw_self" != true ]]; then
        echo "Invalid process list. Clearing aborted." >&2
        exit 1
    fi
}

function path_is_checkable() {
    local path_to_check=$1

    # ps may escape control characters and non-ASCII bytes outside a UTF-8 locale.
    if (LC_ALL=C; [[ "$path_to_check" != *[![:print:]]* ]]); then
        return 0
    fi
    [[ "$process_encoding" == UTF-8 || "$process_encoding" == UTF8 ]] &&
        [[ "$path_to_check" != *[![:print:]]* ]] &&
        printf '%s' "$path_to_check" | iconv -f UTF-8 -t UTF-8 >/dev/null 2>&1
}

function ensure_checkable_path() {
    if ! path_is_checkable "$1"; then
        echo "Cannot safely display or check an installation path in the current locale." \
             "Use a UTF-8 locale and printable paths. Clearing aborted." >&2
        exit 1
    fi
}

function has_equivalent_single_slash() {
    # POSIX allows exactly two leading slashes to have a different meaning.
    [[ "$1" == //* && "$1" != ///* && "$1" -ef "${1#/}" ]]
}

function alias_link_suffix() {
    local remaining=$1 candidate=$2 root=/ parent component path target
    local hops=0
    if [[ "$remaining" == //* && "$remaining" != ///* ]]; then
        root=//
    fi
    parent=$root

    # Compare directory entries before resolving each symlink. Comparing final
    # targets would also match independent links to the same installation.
    while [[ -n "$remaining" ]]; do
        component=${remaining%%/*}
        if [[ "$remaining" == */* ]]; then
            remaining=${remaining#*/}
        else
            remaining=
        fi
        [[ ! "$component" || -x "$parent" ]] || return 2
        case "$component" in
            ''|.) continue ;;
            ..)
                if [[ "$parent" != "$root" ]]; then
                    parent=${parent%/*}
                    if [[ ! "$parent" || "$parent" == / ]]; then
                        parent=$root
                    fi
                fi
                continue ;;
        esac

        if [[ "$component" == "${candidate##*/}" && "$parent" -ef "$PHYSICAL_INSTALL_PATH" ]]; then
            return 0
        fi
        path="${parent%/}/$component"
        if [[ ! -L "$path" ]]; then
            [[ -d "$path" ]] || return 1
            parent=$path
            continue
        fi
        (( ++hops <= 40 )) || return 2
        target="$(readlink "$path" && printf '.')" || return 2
        [[ "$target" == *$'\n.' ]] || return 2
        target="${target%$'\n.'}"
        if [[ "$target" == /* ]]; then
            root=/
            if [[ "$target" == //* && "$target" != ///* ]]; then
                root=//
            fi
            parent=$root
        fi
        remaining="$target${remaining:+/$remaining}"
    done

    # An alias to the candidate's parent or an ancestor also exposes the link.
    local install_parent=$PHYSICAL_INSTALL_PATH
    if [[ "$parent" -ef "$install_parent" ]]; then
        printf '/%s' "${candidate##*/}"
        return 0
    elif [[ "$parent" != //* ]] && has_equivalent_single_slash "$install_parent"; then
        install_parent=${install_parent#/}
    elif [[ "$install_parent" != //* ]] && has_equivalent_single_slash "$parent"; then
        parent=${parent#/}
    fi
    if [[ "$install_parent" == "${parent%/}/"* ]]; then
        printf '/%s/%s' "${install_parent#"${parent%/}/"}" "${candidate##*/}"
        return 0
    fi
    return 1
}

function ensure_no_process() {
    local directory=$1
    local link_only=$2
    local physical_directory="${PHYSICAL_INSTALL_PATH%/}/${directory##*/}"
    local process_path command_line alias_path alias_target alias_directory suffix i
    local leading_slashes path_pattern glob_char
    local -a process_paths=("$directory")
    local -a aliases=()

    if [[ "$INSTALL_PATH" != "$PHYSICAL_INSTALL_PATH" ]]; then
        process_paths+=("$physical_directory")
    fi
    if [[ "$link_only" == true ]]; then
        aliases=("${link_aliases[@]}")
    else
        aliases=("${directory_aliases[@]}")
    fi
    for (( i=0; i < ${#aliases[@]}; i++ )); do
        alias_path=${aliases[i]}
        if [[ "$link_only" == true ]]; then
            [[ "$alias_path" != "$directory" ]] || continue
            suffix="$(alias_link_suffix "${PHYSICAL_INSTALL_PATH%/}/${alias_path##*/}" "$directory")" || {
                [[ $? == 1 ]] && continue
                echo "Cannot inspect installation alias '$alias_path'. Clearing aborted." >&2
                exit 1
            }
        else
            alias_target=${alias_targets[i]}
            alias_directory=$physical_directory
            if [[ "$physical_directory" != //* ]] && has_equivalent_single_slash "$alias_target"; then
                alias_target=${alias_target#/}
            elif [[ "$alias_target" != //* ]] && has_equivalent_single_slash "$physical_directory"; then
                alias_directory=${physical_directory#/}
            fi
            if [[ "$alias_target" == "$alias_directory" || "$alias_target" == "$alias_directory/"* ]]; then
                suffix=''
            elif [[ "$alias_directory" == "${alias_target%/}/"* ]]; then
                suffix="/${alias_directory#"${alias_target%/}/"}"
            else
                continue
            fi
        fi
        process_paths+=("$alias_path$suffix")
        if [[ "$INSTALL_PATH" != "$PHYSICAL_INSTALL_PATH" ]]; then
            process_paths+=("${PHYSICAL_INSTALL_PATH%/}/${alias_path##*/}$suffix")
        fi
    done

    for process_path in "${process_paths[@]}"; do
        if has_equivalent_single_slash "$process_path"; then
            process_paths+=("${process_path#/}")
        fi
    done

    for process_path in "${process_paths[@]}"; do
        ensure_checkable_path "$process_path"
        # Keep the leading spelling and allow repeated slashes only between literal path components.
        leading_slashes=${process_path%%[!/]*}
        path_pattern=${process_path#"$leading_slashes"}
        for glob_char in '\' '*' '?' '[' ']' '(' ')' '|'; do
            path_pattern=${path_pattern//"$glob_char"/\\$glob_char}
        done
        path_pattern=$leading_slashes${path_pattern//\//+(/)}
        for command_line in "${process_commands[@]}"; do
            # Ignore basename continuations, including names such as current-other and current+other.
            if [[ "$command_line" == *$path_pattern ||
                  "$command_line" == *${path_pattern}[![:alnum:]_.+-]* ]]; then
                echo "Exist process corresponding to the directory '${directory}', please stop it before clearing"
                exit 1
            fi
        done
    done
}

process_encoding=$(locale charmap 2>/dev/null) || process_encoding=
ensure_checkable_path "$INSTALL_PATH"
ensure_checkable_path "$PHYSICAL_INSTALL_PATH"

# This prefix covers both Server and Studio, including their downloaded packages.
shopt -s nullglob extglob
candidates=()
directories=()
directory_links=()
link_aliases=()
directory_aliases=()
alias_targets=()
process_commands=()
for file in "${INSTALL_PATH%/}"/hugegraph*; do
    # Validate every path that remove_with_prompt can display before any prompt.
    [[ -d "$file" || -f "$file" ]] || continue
    ensure_checkable_path "$file"
    candidates+=("$file")
    if [[ -d "$file" && -L "$file" ]]; then
        directory_links+=("$file")
    elif [[ -d "$file" ]]; then
        directories+=("$file")
    fi
done
if (( ${#directories[@]} || ${#directory_links[@]} )); then
    # Include hidden aliases in process checks without changing removal candidates.
    for alias_path in "${INSTALL_PATH%/}"/* "${INSTALL_PATH%/}"/.[!.]* "${INSTALL_PATH%/}"/..?*; do
        [[ -L "$alias_path" ]] || continue
        if (( ${#directory_links[@]} )); then
            link_aliases+=("$alias_path")
        fi
        if (( ${#directories[@]} )) && [[ -d "$alias_path" ]]; then
            if ! alias_target="$(resolve_directory_alias "$alias_path")"; then
                echo "Cannot resolve installation alias '$alias_path'. Clearing aborted." >&2
                exit 1
            fi
            directory_aliases+=("$alias_path")
            alias_targets+=("${alias_target%.}")
        fi
    done
    inspect_processes
fi
for directory in "${directories[@]}"; do
    ensure_no_process "$directory" false
done
for directory_link in "${directory_links[@]}"; do
    # Removing the link affects processes using that path, not users of its target.
    ensure_no_process "$directory_link" true
done

for file in "${candidates[@]}"; do
    remove_with_prompt "$file"
done
