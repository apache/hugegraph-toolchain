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
set -euo pipefail

scripts="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../assembly/bin" && pwd)"
root="$(mktemp -d "${TMPDIR:-/tmp}/hugegraph-deploy-test.XXXXXX")"
touch "$root/.deploy-test-only"
trap 'if [[ -f "$root/.deploy-test-only" ]]; then
    find "$root" -type d -exec chmod u+rwx {} \;
    find "$root" -depth -delete
fi' EXIT

export DEPLOY_TEST_ROOT="$root" DEPLOY_TEST_TAR="$(command -v tar)"
export DEPLOY_TEST_MV="$(command -v mv)"
bin="$root/tools install/bin"
mkdir -p "$bin" "$root/fakes" "$root/home" "$root/files" "$root/archives"
cp "$scripts"/{deploy.sh,start-all.sh,util.sh,version-map.yaml,hugegraph} "$bin/"

server=hugegraph-0.8.0
studio=hugegraph-studio-0.8.0
mkdir -p "$root/files/$server"/{bin,conf} "$root/files/$studio"/{bin,conf}
cat > "$root/files/$server/bin/init-store.sh" <<'INIT'
#!/bin/bash
printf 'init\n' >> "$DEPLOY_TEST_ROOT/trace"
INIT
cat > "$root/files/$server/bin/start-hugegraph.sh" <<'SERVER'
#!/bin/bash
printf 'server\n' >> "$DEPLOY_TEST_ROOT/trace"
SERVER
cat > "$root/files/$studio/bin/hugegraph-studio.sh" <<'STUDIO'
#!/bin/bash
[[ "$PWD" == "$(cd -P "$(dirname "$0")/.." && pwd)" ]] || exit 1
printf 'studio\n' >> "$DEPLOY_TEST_ROOT/trace"
STUDIO
chmod +x "$root/files/$server/bin/"* "$root/files/$studio/bin/"*
printf 'restserver.url=http://original:8080\n' > "$root/files/$server/conf/rest-server.properties"
printf 'studio.server.host=original\nstudio.server.port=9001\ngraph.server.host=original\n' \
    > "$root/files/$studio/conf/hugegraph-studio.properties"

for package in "$server" "$studio"; do
    mkdir "$root/files/$package/doc"
    printf 'Release notes\n' > "$root/files/$package/doc/release.txt"
    chmod 555 "$root/files/$package/doc"
    "$DEPLOY_TEST_TAR" -zcf "$root/archives/$package.tar.gz" -C "$root/files" "$package"
    if command -v sha256sum >/dev/null; then
        digest="$(sha256sum < "$root/archives/$package.tar.gz")"
    else
        digest="$(shasum -a 256 < "$root/archives/$package.tar.gz")"
    fi
    printf '%s  %s.tar.gz\n' "${digest%% *}" "$package" >> "$root/trusted.sha256"
done
head -n 1 "$root/trusted.sha256" > "$root/server-only.sha256"
tail -n 1 "$root/trusted.sha256" > "$root/studio-only.sha256"

cat > "$root/fakes/curl" <<'CURL'
#!/bin/bash
set -eu
if [[ "$1" == -o ]]; then
    [[ "$*" == *"http://"*":9001" ]] || exit 92
    for (( i=0; i<100; i++ )); do
        if grep -Fqx studio "$DEPLOY_TEST_ROOT/trace"; then
            printf '200'
            exit 0
        fi
        sleep 0.02
    done
    exit 93
fi
[[ "$1" == --disable ]]
shift
dest= url= proto= redirects= failed_http=false
while (( $# )); do
    case "$1" in
        --fail) failed_http=true; shift ;;
        --location|--silent|--show-error) shift ;;
        --proto) proto="$2"; shift 2 ;;
        --proto-redir) redirects="$2"; shift 2 ;;
        --output) dest="$2"; shift 2 ;;
        --) url="$2"; shift 2 ;;
        *) exit 90 ;;
    esac
done
[[ "$proto" == '=https' && "$redirects" == '=https' && "$failed_http" == true ]]
[[ "$url" == https://* && "$dest" == */.hugegraph-deploy.*/* ]]
printf 'download %s\n' "$url" >> "$DEPLOY_TEST_ROOT/trace"
if [[ "${url##*/}" == "${DEPLOY_TEST_FAIL_ARCHIVE:-}" ]]; then
    printf 'truncated archive\n' > "$dest"
    echo "Fixture download failed" >&2
    exit 22
fi
cp "$DEPLOY_TEST_ROOT/archives/${url##*/}" "$dest"
CURL
cat > "$root/fakes/wget" <<'WGET'
#!/bin/bash
printf 'unverified wget\n' >> "$DEPLOY_TEST_ROOT/trace"
exit 91
WGET
cat > "$root/fakes/tar" <<'TAR'
#!/bin/bash
printf 'extract %s\n' "${2##*/}" >> "$DEPLOY_TEST_ROOT/trace"
exec "$DEPLOY_TEST_TAR" "$@"
TAR
cat > "$root/fakes/mv" <<'MV'
#!/bin/bash
set -eu
if [[ "$1" == -n && "${3##*/}" == "${DEPLOY_TEST_RACE_ARCHIVE:-}" ]]; then
    # Populate the previously absent cache just before the real no-clobber move.
    cache="$4${3##*/}"
    if [[ "${DEPLOY_TEST_RACE_BAD:-}" ]]; then
        printf 'new invalid cache\n' > "$cache"
    else
        cp "$DEPLOY_TEST_ROOT/archives/${3##*/}" "$cache"
    fi
fi
exec "$DEPLOY_TEST_MV" "$@"
MV
chmod +x "$root/fakes/"*
export PATH="$root/fakes:$PATH"

fail() {
    printf 'FAIL: %s\n' "$1" >&2
    exit 1
}

run_deploy() (
    cd "$root"
    env HOME="$root/home" bash "$bin/hugegraph" deploy -v 0.8 "$@" > "$root/result.log" 2>&1
)

expect_rejected() {
    local expected=$1
    shift
    if run_deploy "$@"; then
        fail "deployment unexpectedly succeeded: $*"
    fi
    if ! grep -Fq "$expected" "$root/result.log"; then
        cat "$root/result.log"
        fail "expected diagnostic: $expected"
    fi
    if grep -Eq '^(extract|init|server|studio)' "$root/trace"; then
        fail "deployment extracted or started a rejected package"
    fi
}

: > "$root/trace"
expect_rejected "installation path without whitespace" -p 'unsupported install' -m trusted.sha256
[[ ! -e "$root/unsupported install" && ! -s "$root/trace" ]] || fail "unsupported path wrote state"
mkdir "$root/spaced parent"
ln -s "$root/spaced parent" "$root/alias"
expect_rejected "installation path without whitespace" -p alias/install -m trusted.sha256
[[ ! -e "$root/spaced parent/install" && ! -s "$root/trace" ]] || fail "spaced resolved path wrote state"

expect_rejected "A trusted SHA-256 manifest" -p missing
[[ ! -e "$root/missing" && ! -s "$root/trace" ]] || fail "missing manifest had side effects"

expect_rejected "exactly one valid SHA-256 entry for '$studio.tar.gz'" \
    -p partial -m server-only.sha256 -u 'https://mirror.example/packages'
[[ ! -s "$root/trace" && ! -e "$root/home/hugegraph-download-url-prefix" ]] || fail "partial preflight wrote state"

cat "$root/trusted.sha256" "$root/server-only.sha256" > "$root/duplicate.sha256"
expect_rejected "exactly one valid SHA-256 entry for '$server.tar.gz'" -p duplicate -m duplicate.sha256
[[ ! -s "$root/trace" ]] || fail "duplicate digest reached the downloader"

expect_rejected "Package downloads require HTTPS" -p insecure -m trusted.sha256 -u 'http://mirror.example'
[[ ! -s "$root/trace" && ! -e "$root/insecure" ]] || fail "insecure prefix had side effects"

mkdir "$root/cache"
cp "$root/archives/$server.tar.gz" "$root/cache/"
printf 'untrusted Studio cache\n' > "$root/cache/$studio.tar.gz"
expect_rejected "A trusted SHA-256 manifest" -p cache
expect_rejected "SHA-256 mismatch for '$studio.tar.gz'" -p cache -m trusted.sha256
[[ ! -s "$root/trace" && ! -e "$root/cache/$server" ]] || fail "verification extracted an earlier package"
[[ "$(cat "$root/cache/$studio.tar.gz")" == "untrusted Studio cache" ]] || fail "stale cache was modified"

export DEPLOY_TEST_FAIL_ARCHIVE="$studio.tar.gz"
expect_rejected "Fixture download failed" -p truncated -m trusted.sha256
unset DEPLOY_TEST_FAIL_ARCHIVE
[[ -z "$(find "$root/truncated" -mindepth 1 -print)" ]] || fail "failed transfer published or kept staged state"

: > "$root/trace"
run_deploy -p verified-install -m trusted.sha256 || { cat "$root/result.log"; exit 1; }
cat > "$root/expected" <<'TRACE'
download https://github.com/apache/hugegraph/releases/download/v0.8.0/hugegraph-0.8.0.tar.gz
download https://github.com/hugegraph/hugegraph-studio/releases/download/v0.8.0/hugegraph-studio-0.8.0.tar.gz
extract hugegraph-0.8.0.tar.gz
extract hugegraph-studio-0.8.0.tar.gz
init
server
studio
TRACE
diff -u "$root/expected" "$root/trace"
for package in "$server" "$studio"; do
    cmp "$root/archives/$package.tar.gz" "$root/verified-install/$package.tar.gz"
    [[ -n "$(find "$root/verified-install/$package/doc" -maxdepth 0 -perm -0500 ! -perm -0200 -print)" ]] ||
        fail "deployment changed the installed read-only directory permissions: $package"
done
[[ -z "$(find "$root/verified-install" -maxdepth 1 -name '.hugegraph-deploy.*' -print)" ]] || fail "staging remains"

: > "$root/trace"
mkdir "$root/verified-cache"
cp "$root/archives/"* "$root/verified-cache/"
for package in "$server" "$studio"; do
    ln "$root/verified-cache/$package.tar.gz" "$root/cached-$package.tar.gz"
done
run_deploy -p verified-cache -m trusted.sha256 || { cat "$root/result.log"; exit 1; }
printf 'extract %s.tar.gz\nextract %s.tar.gz\ninit\nserver\nstudio\n' "$server" "$studio" > "$root/expected"
diff -u "$root/expected" "$root/trace"
for package in "$server" "$studio"; do
    [[ "$root/verified-cache/$package.tar.gz" -ef "$root/cached-$package.tar.gz" ]] ||
        fail "verified cache was replaced: $package"
    cmp "$root/archives/$package.tar.gz" "$root/verified-cache/$package.tar.gz"
done

: > "$root/trace"
export DEPLOY_TEST_RACE_ARCHIVE="$server.tar.gz"
run_deploy -p raced-cache -m trusted.sha256 || { cat "$root/result.log"; fail "valid arriving cache blocked deployment"; }
grep -Fqx studio "$root/trace" || fail "deployment did not start both components after cache arrival"
cmp "$root/archives/$server.tar.gz" "$root/raced-cache/$server.tar.gz"

: > "$root/trace"
export DEPLOY_TEST_RACE_ARCHIVE="$studio.tar.gz" DEPLOY_TEST_RACE_BAD=true
if run_deploy -p raced-invalid -m trusted.sha256; then
    fail "accepted an invalid arriving cache"
fi
grep -Fq "SHA-256 mismatch for '$studio.tar.gz'" "$root/result.log"
[[ "$(cat "$root/raced-invalid/$studio.tar.gz")" == "new invalid cache" ]] || fail "arriving cache was overwritten"
[[ ! -e "$root/raced-invalid/$server" && ! -e "$root/raced-invalid/$studio" ]] ||
    fail "deployment left component directories after invalid cache arrival"
[[ -z "$(find "$root/raced-invalid" -maxdepth 1 -name '.hugegraph-deploy.*' -print)" ]] ||
    fail "deployment left staging after invalid cache arrival"
if grep -Eq '^(init|server|studio)' "$root/trace"; then
    fail "deployment started after invalid cache arrival"
fi
unset DEPLOY_TEST_RACE_ARCHIVE DEPLOY_TEST_RACE_BAD

: > "$root/trace"
run_deploy -p verified-install || { cat "$root/result.log"; exit 1; }
printf 'init\nserver\nstudio\n' > "$root/expected"
diff -u "$root/expected" "$root/trace"

: > "$root/trace"
if ! env HOME="$root/home" bash "$bin/hugegraph" start-all -v 0.8 -p "$root/verified-install" \
    > "$root/result.log" 2>&1; then
    cat "$root/result.log"
    fail "standalone start-all failed from Toolchain path with spaces"
fi
printf 'server\nstudio\n' > "$root/expected"
diff -u "$root/expected" "$root/trace"

: > "$root/trace"
mkdir "$root/mixed"
cp -R "$root/files/$server" "$root/mixed/"
printf 'preserved\n' > "$root/mixed/$server/keep.txt"
run_deploy -p mixed -m studio-only.sha256 -u 'https://mirror.example/packages/' || { cat "$root/result.log"; exit 1; }
cat > "$root/expected" <<'TRACE'
download https://mirror.example/packages/hugegraph-studio/releases/download/v0.8.0/hugegraph-studio-0.8.0.tar.gz
extract hugegraph-studio-0.8.0.tar.gz
init
server
studio
TRACE
diff -u "$root/expected" "$root/trace"
[[ "$(cat "$root/mixed/$server/keep.txt")" == preserved ]] || fail "existing Server directory was replaced"
grep -Fxq 'https://mirror.example/packages/' "$root/home/hugegraph-download-url-prefix"

# Check launcher dispatch without invoking actual cleanup or process shutdown.
cat > "$bin/clear.sh" <<'CLEAR'
#!/bin/bash
[[ $# == 1 && "$1" == "fixture argument" ]] || exit 1
printf 'clear\n' >> "$DEPLOY_TEST_ROOT/trace"
CLEAR
cat > "$bin/stop-all.sh" <<'STOP'
#!/bin/bash
printf 'stop-all\n' >> "$DEPLOY_TEST_ROOT/trace"
STOP
: > "$root/trace"
bash "$bin/hugegraph" clear "fixture argument" > "$root/result.log" 2>&1 \
    || { cat "$root/result.log"; fail "clear launcher dispatch failed"; }
bash "$bin/hugegraph" stop-all > "$root/result.log" 2>&1 \
    || { cat "$root/result.log"; fail "stop-all launcher dispatch failed"; }
printf 'clear\nstop-all\n' > "$root/expected"
diff -u "$root/expected" "$root/trace"

printf '%s\n' 'Deployment archive checks passed'
