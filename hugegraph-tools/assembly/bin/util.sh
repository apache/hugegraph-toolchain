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

function command_available() {
    local cmd=$1
    command -v $cmd >/dev/null 2>&1
    return $?
}

# read a property from .properties file
function read_property() {
    # file path
    file_name=$1
    # replace "." to "\."
    property_name=$(echo $2 | sed 's/\./\\\./g')
    cat $file_name | sed -n -e "s/^[ ]*//g;/^#/d;s/^$property_name=//p" | tail -1
}

function write_property() {
    local file=$1
    local key=$2
    local value=$3

    local os=$(uname)
    case $os in
        # Note: in mac os should use sed -i '' "xxx" to replace string,
        # otherwise prompt 'command c expects \ followed by text'.
        # See http://www.cnblogs.com/greedy-day/p/5952899.html
        Darwin) sed -i '' "s!$key=.*!$key=$value!g" "$file" ;;
        *) sed -i "s!$key=.*!$key=$value!g" "$file" ;;
    esac
}

function parse_yaml() {
    local file=$1
    local version=$2
    local module=$3

    sed '/^[[:space:]]*#/d' "$file" | tr -d '\n {}' | awk -F',+|:' '''{
        pre="";
        for(i=1; i<=NF; ) {
            if(match($i, /version/)) {
                pre=$i;
                i+=1
            } else {
                result[pre"-"$i] = $(i+1);
                i+=2
            }
        }
    } END {for(e in result) {print e": "result[e]}}''' |
        awk -F ': ' -v key="version-${version#version-}-$module" '$1 == key {print $2}'
}

function process_num() {
    num=$(ps -ef | grep $1 | grep -v grep | wc -l)
    return $num
}

function process_id() {
    pid=$(ps -ef | grep $1 | grep -v grep | awk '{print $2}')
    return $pid
}

# check the port of rest server is occupied
function check_port() {
    local port=$(echo $1 | awk -F':' '{print $3}')
    if ! command_available "lsof"; then
        echo "Required lsof but it is unavailable"
        exit 1
    fi
    lsof -i :$port >/dev/null
    # Centos 7
    # ss -lnp | grep $port >/dev/null
    if [ $? -eq 0 ]; then
        echo "The port $port has already been used"
        exit 1
    fi
}

function crontab_append() {
    local job="$1"
    crontab -l | grep -F "$job" >/dev/null 2>&1
    if [ $? -eq 0 ]; then
        return 1
    fi
    (
        crontab -l
        echo "$job"
    ) | crontab -
}

function crontab_remove() {
    local job="$1"
    # check exist before remove
    crontab -l | grep -F "$job" >/dev/null 2>&1
    if [ $? -eq 1 ]; then
        return 0
    fi

    crontab -l | grep -Fv "$job" | crontab -

    # Check exist after remove
    crontab -l | grep -F "$job" >/dev/null 2>&1
    if [ $? -eq 0 ]; then
        return 1
    else
        return 0
    fi
}

# wait_for_startup friendly_name host port timeout_s
function wait_for_startup() {
    local server_name="$1"
    local server_url="$2"
    local timeout_s="$3"

    local now_s=$(date '+%s')
    local stop_s=$((now_s + timeout_s))

    local status

    echo -n "Connecting to $server_name ($server_url)"
    while [ $now_s -le $stop_s ]; do
        echo -n .
        status=$(curl -o /dev/null -s -w %{http_code} $server_url)
        if [ $status -eq 200 ]; then
            echo "OK"
            return 0
        fi
        sleep 2
        now_s=$(date '+%s')
    done

    echo "The operation timed out when attempting to connect to $server_url" >&2
    return 1
}

function free_memory() {
    local free=""
    local os=$(uname)
    if [ "$os" == "Linux" ]; then
        local mem_free=$(cat /proc/meminfo | grep -w "MemFree" | awk '{print $2}')
        local mem_buffer=$(cat /proc/meminfo | grep -w "Buffers" | awk '{print $2}')
        local mem_cached=$(cat /proc/meminfo | grep -w "Cached" | awk '{print $2}')
        if [[ "$mem_free" == "" || "$mem_buffer" == "" || "$mem_cached" == "" ]]; then
            echo "Failed to get free memory"
            exit 1
        fi
        free=$(expr $mem_free + $mem_buffer + $mem_cached)
        free=$(expr $free / 1024)
    elif [ "$os" == "Darwin" ]; then
        local pages_free=$(vm_stat | awk '/Pages free/{print $0}' | awk -F'[:.]+' '{print $2}' | tr -d " ")
        local pages_inactive=$(vm_stat | awk '/Pages inactive/{print $0}' | awk -F'[:.]+' '{print $2}' | tr -d " ")
        local pages_available=$(expr $pages_free + $pages_inactive)
        free=$(expr $pages_available \* 4096 / 1024 / 1024)
    else
        echo "Unsupported operating system $os"
        exit 1
    fi
    echo $free
}

function calc_xmx() {
    local min_mem=$1
    local max_mem=$2
    # Get machine available memory
    local free=$(free_memory)
    local half_free=$((free / 2))

    local xmx=$min_mem
    if [[ "$free" -lt "$min_mem" ]]; then
        exit 1
    elif [[ "$half_free" -ge "$max_mem" ]]; then
        xmx=$max_mem
    elif [[ "$half_free" -lt "$min_mem" ]]; then
        xmx=$min_mem
    else
        xmx=$half_free
    fi
    echo $xmx
}

function remove_with_prompt() {
    local path=$1
    local tips=""

    if [ -d "$path" ]; then
        tips="Remove directory '$path' and all sub files [y/n]?"
    elif [ -f "$path" ]; then
        tips="Remove file '$path' [y/n]?"
    else
        return 0
    fi

    read -p "$tips " yn
    case $yn in
        [Yy]* ) rm -rf "$path";;
        * ) ;;
    esac
}

function ensure_path_writable() {
    local path=$1
    # Ensure input path exist
    if [ ! -d "${path}" ]; then
        mkdir -p -- "${path}"
    fi
    # Check for write permission
    if [ ! -w "${path}" ]; then
        echo "No write permission on directory ${path}"
        exit 1
    fi
}

function get_ip() {
    local os=$(uname)
    local loopback="127.0.0.1"
    local ip=""
    case $os in
        Linux)
            if command_available "ifconfig"; then
                ip=$(ifconfig | grep 'inet addr:' | grep -v "$loopback" | cut -d: -f2 | awk '{ print $1}')
            elif command_available "ip"; then
                ip=$(ip addr | grep 'state UP' -A2 | tail -n1 | awk '{print $2}' | awk -F"/" '{print $1}')
            else
                ip=$loopback
            fi
            ;;
        FreeBSD|OpenBSD|Darwin)
            if command_available "ifconfig"; then
                ip=$(ifconfig | grep -E 'inet.[0-9]' | grep -v "$loopback" | awk '{ print $2}')
            else
                ip=$loopback
            fi
            ;;
        SunOS)
            if command_available "ifconfig"; then
                ip=$(ifconfig -a | grep inet | grep -v "$loopback" | awk '{ print $2} ')
            else
                ip=$loopback
            fi
            ;;
        *) ip=$loopback;;
    esac
    echo $ip
}

function archive_digest() {
    local manifest=$1 archive=$2
    if [[ ! -f "$manifest" || ! -r "$manifest" ]]; then
        echo "A trusted SHA-256 manifest (-m) is required for '$archive'" >&2
        return 1
    fi
    awk -v archive="$archive" '
        NF == 2 {
            name = $2
            sub(/^\*/, "", name)
            sub(/\r$/, "", name)
            if (name == archive) {
                matches++
                if (length($1) == 64 && $1 ~ /^[[:xdigit:]]+$/) {
                    digest = tolower($1)
                }
            }
        }
        END {
            if (matches != 1 || digest == "") {
                exit 1
            }
            print digest
        }
    ' < "$manifest" || {
        echo "Expected exactly one valid SHA-256 entry for '$archive'" >&2
        return 1
    }
}

function stage_verified_archive() {
    local cache=$1 url=$2 expected=$3 staged=$4
    if [[ -e "$cache" || -L "$cache" ]]; then
        if [[ ! -f "$cache" || -L "$cache" ]]; then
            echo "Cached archive '$cache' must be a regular file" >&2
            return 1
        fi
        cp -- "$cache" "$staged" || return 1
    else
        if [[ "$url" != https://* ]]; then
            echo "Package downloads require HTTPS" >&2
            return 1
        fi
        # Ignore curl configuration so it cannot weaken TLS or redirect restrictions.
        curl --disable --fail --location --silent --show-error --proto '=https' \
             --proto-redir '=https' --output "$staged" -- "$url" || return 1
    fi
    verify_archive_checksum "$staged" "$expected"
}

function verify_archive_checksum() {
    local archive=$1 expected=$2 actual
    if command_available sha256sum; then
        actual=$(sha256sum < "$archive") || return 1
    elif command_available shasum; then
        actual=$(shasum -a 256 < "$archive") || return 1
    else
        echo "Required sha256sum or shasum is unavailable" >&2
        return 1
    fi
    if [[ "${actual%% *}" != "$expected" ]]; then
        echo "SHA-256 mismatch for '${archive##*/}'" >&2
        return 1
    fi
}

###########################################################################

function wait_for_shutdown() {
    local p_name="$1"
    local timeout_s="$2"

    local now_s=$(date '+%s')
    local stop_s=$((now_s + timeout_s))

    while [ $now_s -le $stop_s ]; do
        process_status "$p_name" >/dev/null
        if [ $? -eq 1 ]; then
            # Class not found in the jps output. Assume that it stopped.
            return 0
        fi
        sleep 2
        now_s=$(date '+%s')
    done

    echo "$p_name shutdown timeout(exceeded $timeout_s seconds)" >&2
    return 1
}

function process_status() {
    local p=$(ps -ef | grep "$1" | grep -v grep | awk '{print $2}')
    if [ -n "$p" ]; then
        echo "$1 is running with pid $p"
        return 0
    else
        echo "The process $1 does not exist"
        return 1
    fi
}

function kill_process() {
    local pids=$(ps -ef | grep "$1" | grep -v grep | awk '{print $2}' | xargs)

    if [ "$pids" = "" ]; then
        echo "There is no $1 process"
    fi

    for pid in "${pids[@]}"; do
        if [ -z "$pid" ]; then
            echo "The process $1 does not exist"
            return
        fi
        echo "Killing $1 (pid $pid)..." >&2
        case "$(uname)" in
            CYGWIN*) taskkill /F /PID "$pid" ;;
            *)       kill "$pid" ;;
        esac
    done
}
