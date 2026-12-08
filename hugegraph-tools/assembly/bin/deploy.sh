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
VERSION=""
INSTALL_PATH=""
DOWNLOAD_LINK_PREFIX=""
CHECKSUM_FILE=""
SAVE_DOWNLOAD_PREFIX=false
DOWNLOAD_LINK_PREFIX_CONFIG="${HOME}/hugegraph-download-url-prefix"

function print_usage() {
    echo "Usage: $0 -v VERSION -p INSTALL_PATH [-u HTTPS_PREFIX] [-m SHA256_MANIFEST]"
    echo "A trusted SHA-256 manifest is required for packages that are not already installed."
}

while getopts "v:p:u:m:" arg; do
    case ${arg} in
        v) VERSION="$OPTARG" ;;
        p) INSTALL_PATH="$OPTARG" ;;
        u) DOWNLOAD_LINK_PREFIX="$OPTARG"; SAVE_DOWNLOAD_PREFIX=true ;;
        m) CHECKSUM_FILE="$OPTARG" ;;
        ?) print_usage && exit 1 ;;
    esac
done

if [[ "$VERSION" = "" || "$INSTALL_PATH" = "" ]]; then
    print_usage
    exit 1
fi

if [[ "$SAVE_DOWNLOAD_PREFIX" == true && "$DOWNLOAD_LINK_PREFIX" != https://* ]]; then
    echo "Package downloads require HTTPS" >&2
    exit 1
fi
if [[ "$DOWNLOAD_LINK_PREFIX" == "" && -f "$DOWNLOAD_LINK_PREFIX_CONFIG" ]]; then
    DOWNLOAD_LINK_PREFIX=$(sed -n '1p' "$DOWNLOAD_LINK_PREFIX_CONFIG")
fi
if [[ -n "$CHECKSUM_FILE" && "$CHECKSUM_FILE" != /* ]]; then
    CHECKSUM_FILE="$PWD/$CHECKSUM_FILE"
fi
if [[ "$INSTALL_PATH" != /* ]]; then
    INSTALL_PATH="$PWD/$INSTALL_PATH"
fi
# The packaged legacy launchers split their own installation paths on whitespace.
install_parent="$INSTALL_PATH"
while [[ ! -d "$install_parent" ]]; do
    install_parent="$(dirname -- "$install_parent")"
done
install_parent="$(cd -- "$install_parent" && pwd -P)" || exit 1
if [[ "$INSTALL_PATH" == *[[:space:]]* || "$install_parent" == *[[:space:]]* ]]; then
    echo "Legacy deployment requires an installation path without whitespace" >&2
    exit 1
fi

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
. "${BIN}"/util.sh

cd "${BIN}" || exit

# Check input version can be found in version-map.yaml
OPTIONAL_VERSIONS=$(cat version-map.yaml | grep 'version' | awk -F ':' '{print $1}' | xargs)
VERSION=${VERSION#version-}
if [[ ! "$VERSION" =~ ^[0-9]+\.[0-9]+$ ||
      " $OPTIONAL_VERSIONS " != *" version-$VERSION "* ]]; then
    echo "Invalid version '${VERSION}' for hugegraph, the optional values are [$OPTIONAL_VERSIONS]"
    exit 1
fi

# Parse module version from 'version-map.yaml'
SERVER_VERSION=$(parse_yaml version-map.yaml "${VERSION}" "server")
if [ "$SERVER_VERSION" = "" ]; then
    echo "Not found the key '$VERSION.server' in version-map.yaml"
    exit 1
fi
STUDIO_VERSION=$(parse_yaml version-map.yaml "${VERSION}" "studio")
if [ "$STUDIO_VERSION" = "" ]; then
    echo "Not found the key '$VERSION.studio' in version-map.yaml"
    exit 1
fi

# Download and unzip
ARCHIVE_FORMAT=".tar.gz"

# HugeGraphServer dir and tar package name
SERVER_DIR="hugegraph-${SERVER_VERSION}"
SERVER_TAR=${SERVER_DIR}${ARCHIVE_FORMAT}

# HugeGraphStudio dir and tar package name
STUDIO_DIR="hugegraph-studio-${STUDIO_VERSION}"
STUDIO_TAR=${STUDIO_DIR}${ARCHIVE_FORMAT}

SERVER_PREFIX=${DOWNLOAD_LINK_PREFIX:-https://github.com/apache}
STUDIO_PREFIX=${DOWNLOAD_LINK_PREFIX:-https://github.com/hugegraph}
SERVER_DOWNLOAD_URL="${SERVER_PREFIX%/}/hugegraph/releases/download/v${SERVER_VERSION}/${SERVER_TAR}"
STUDIO_DOWNLOAD_URL="${STUDIO_PREFIX%/}/hugegraph-studio/releases/download/v${STUDIO_VERSION}/${STUDIO_TAR}"

dirs=("$SERVER_DIR" "$STUDIO_DIR")
archives=("$SERVER_TAR" "$STUDIO_TAR")
urls=("$SERVER_DOWNLOAD_URL" "$STUDIO_DOWNLOAD_URL")
missing=()
digests=()
for i in "${!dirs[@]}"; do
    target="$INSTALL_PATH/${dirs[i]}"
    if [[ -d "$target" ]]; then
        continue
    fi
    if [[ -e "$target" || -L "$target" ]]; then
        echo "Installation target '$target' is not a directory" >&2
        exit 1
    fi
    digests[i]=$(archive_digest "$CHECKSUM_FILE" "${archives[i]}") || exit 1
    missing+=("$i")
done

ensure_path_writable "$INSTALL_PATH"
INSTALL_PATH="$(cd -- "$INSTALL_PATH" && pwd -P)" || exit 1
if (( ${#missing[@]} )); then
    stage=$(mktemp -d "$INSTALL_PATH/.hugegraph-deploy.XXXXXX") || exit 1
    # An extracted package can leave read-only directories in staging on failure.
    trap 'find "$stage" -type d -exec chmod u+rwx {} \;
          find "$stage" -depth -delete' EXIT
    # Verify both packages before extracting either, including cached archives.
    for i in "${missing[@]}"; do
        archive=${archives[i]}
        stage_verified_archive "$INSTALL_PATH/$archive" "${urls[i]}" "${digests[i]}" "$stage/$archive" || exit 1
    done
    for i in "${missing[@]}"; do
        mkdir "$stage/$i" || exit 1
        tar -zxf "$stage/${archives[i]}" -C "$stage/$i" || exit 1
        extracted="$stage/$i/${dirs[i]}"
        if [[ ! -d "$extracted" || -L "$extracted" ]]; then
            echo "Archive '${archives[i]}' did not contain '${dirs[i]}'" >&2
            exit 1
        fi
    done
    for i in "${missing[@]}"; do
        archive=${archives[i]}
        cache="$INSTALL_PATH/$archive"
        if [[ ! -e "$cache" && ! -L "$cache" ]]; then
            staged="$stage/$archive"
            # mv -n can report either success or failure when skipping a new cache.
            if ! mv -n -- "$staged" "$INSTALL_PATH/" || [[ -e "$staged" ]]; then
                if [[ ! -f "$cache" || -L "$cache" ]]; then
                    echo "Could not publish archive '$cache'" >&2
                    exit 1
                fi
                verify_archive_checksum "$cache" "${digests[i]}" || exit 1
            fi
        fi
    done
    # Finish archive publication before exposing any installed component.
    for i in "${missing[@]}"; do
        extracted="$stage/$i/${dirs[i]}"
        mv -n -- "$extracted" "$INSTALL_PATH/" || exit 1
        if [[ -e "$extracted" ]]; then
            echo "Installation target '${dirs[i]}' appeared during deployment" >&2
            exit 1
        fi
    done
fi

if [[ "$SAVE_DOWNLOAD_PREFIX" == true ]]; then
    printf '%s\n' "$DOWNLOAD_LINK_PREFIX" > "$DOWNLOAD_LINK_PREFIX_CONFIG" || exit 1
fi

IP=$(get_ip)

function config_hugegraph_server() {
    local rest_server_conf="$SERVER_DIR/conf/rest-server.properties"
    local server_url="http://$IP:8080"

    write_property "$rest_server_conf" "restserver\.url" "$server_url"
}

function config_hugegraph_studio() {
    local studio_server_conf="$STUDIO_DIR/conf/hugegraph-studio.properties"

    write_property "$studio_server_conf" "studio\.server\.host" "$IP"
    write_property "$studio_server_conf" "graph\.server\.host" "$IP"
}

cd "${INSTALL_PATH}" || exit
config_hugegraph_server
config_hugegraph_studio

"${SERVER_DIR}"/bin/init-store.sh

"${BIN}"/start-all.sh -v "${VERSION}" -p "${INSTALL_PATH}"
