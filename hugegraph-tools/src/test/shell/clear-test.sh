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
set -euo pipefail

scripts="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../assembly/bin" && pwd)"
root=$(mktemp -d "${TMPDIR:-/tmp}/hugegraph-clear-test.XXXXXX")
root=$(cd "$root" && pwd -P)
touch "$root/.clear-test-only"
trap 'if [[ -f "$root/.clear-test-only" ]]; then find "$root" -depth -delete; fi' EXIT

mkdir -p "$root/bin" "$root/fakes" "$root/installs [test]" "$root/unrelated"
cp "$scripts"/{clear.sh,util.sh} "$root/bin/"
install="$root/installs [test]"
server="$install/hugegraph-1.8.0"
studio="$install/hugegraph-studio-1.0.0"
archive="$install/hugegraph-1.8.0.tar.gz"
link="$install/hugegraph-link"
mkdir "$server" "$studio"
touch "$server/sentinel" "$studio/sentinel" "$archive" "$root/unrelated/sentinel"
ln -s "$root/unrelated" "$link"
ln -s "$root/nonexistent" "$install/hugegraph-dangling-link"

export CLEAR_FIXTURE_ROOT="$root" CLEAR_FIXTURE_INSTALL="$install" CLEAR_TEST_PID=$$
export PATH="$root/fakes:/usr/bin:/bin"

cat > "$root/fakes/ps" <<'FAKE_PS'
#!/bin/bash
[[ -f "$CLEAR_FIXTURE_ROOT/.clear-test-only" ]] || exit 97
printf '%s\n' probe >> "$CLEAR_FIXTURE_ROOT/operations"
case "$*" in
    '-Aww -o pid= -o args=')
        if [[ "${FIXTURE_PS_MODE:-}" == malformed ]]; then
            printf '%s\n' 'unreadable snapshot'
            exit 0
        fi
        printf '%s %s\n' "$PPID" "bash clear.sh -p $CLEAR_FIXTURE_INSTALL/hugegraph-1.8.0"
        if [[ -n "${FIXTURE_WRAPPER_PID:-}" && "$FIXTURE_WRAPPER_PID" != "$PPID" ]]; then
            /bin/ps -ww -p "$FIXTURE_WRAPPER_PID" -o pid= -o args= || exit 97
        fi
        active_processes=${FIXTURE_PROCESS_LIST:-}
        if [[ "${LC_ALL:-}" == C && -n "${FIXTURE_C_PROCESS_LIST:-}" ]]; then
            active_processes=$FIXTURE_C_PROCESS_LIST
        fi
        if [[ -n "$active_processes" ]]; then
            printf '%s\n' "$active_processes"
        fi
        [[ "${FIXTURE_PS_MODE:-}" != failed ]]
        ;;
    -ef)
        if [[ -n "${FIXTURE_PROCESS_LIST:-}" ]]; then
            printf 'fixture %s\n' "$FIXTURE_PROCESS_LIST"
        fi
        [[ "${FIXTURE_PS_MODE:-}" != failed ]]
        ;;
    *) exit 97 ;;
esac
FAKE_PS
cat > "$root/fakes/rm" <<'FAKE_RM'
#!/bin/bash
[[ $# == 2 && "$1" == -rf && -f "$CLEAR_FIXTURE_ROOT/.clear-test-only" ]] || exit 97
case "$2" in
    "$CLEAR_FIXTURE_INSTALL"/hugegraph*) ;;
    *) exit 97 ;;
esac
printf '%s\n' "remove $2" >> "$CLEAR_FIXTURE_ROOT/operations"
# Never delete real directories or files. Exercise link-only deletion on the exact test link.
if [[ "$2" == "$CLEAR_FIXTURE_INSTALL/hugegraph-link" && -L "$2" ]]; then
    unlink "$2"
fi
FAKE_RM
chmod +x "$root/fakes/ps" "$root/fakes/rm"
[[ "$(command -v ps)" == "$root/fakes/ps" && "$(command -v rm)" == "$root/fakes/rm" ]]
cat >> "$root/bin/util.sh" <<'TRACK_PROMPT'

# read -p omits its prompt for redirected input. Record actual reads before delegating.
read() {
    if [[ "$1" == -p ]]; then
        printf '%s\n' "prompt $2" >> "$CLEAR_FIXTURE_ROOT/operations"
    fi
    builtin read "$@"
}
TRACK_PROMPT

fail() {
    printf 'FAIL: %s\n' "$1" >&2
    cat "$root/output" "$root/operations" >&2
    exit 1
}

# Studio sorts after the idle Server and archive. Neither should prompt or remove yet.
: > "$root/operations"
export FIXTURE_PROCESS_LIST="123456789 java -Dhome=$studio/bin"
if /bin/bash "$root/bin/clear.sh" -p "$install" > "$root/output" 2>&1 <<'ANSWERS'
y
y
y
y
ANSWERS
then
    fail 'an active Studio install should block clearing'
fi
grep -Fq "${studio}" "$root/output" || fail 'the active installation should be named'
if grep -Eq '^(prompt|remove) ' "$root/operations"; then
    fail 'the entire candidate list must be checked before any prompt or removal'
fi
[[ -f "$server/sentinel" && -f "$studio/sentinel" ]] || fail 'both installations should be intact'

# A symlink used as the installation root can also refer to a running physical installation.
: > "$root/operations"
ln -s "$install" "$root/install alias"
if /bin/bash "$root/bin/clear.sh" -p "$root/install alias" </dev/null > "$root/output" 2>&1; then
    fail 'a running installation reached through a root symlink must also block clearing'
fi
grep -Fq "please stop it before clearing" "$root/output" || fail 'the alias should report the running process'
if grep -Eq '^(prompt|remove) ' "$root/operations"; then
    fail 'checking an alias must also precede any prompt or removal'
fi

# Bash can preserve two leading slashes. An absolute symlink may resolve to just one.
doubled_install="/$install"
if [[ "$doubled_install" -ef "$install" ]]; then
    absolute_alias="$install/current-absolute"
    ln -s "$server" "$absolute_alias"
    for active_path in "$server/bin" "/$server/bin" "$absolute_alias/bin" "/$absolute_alias/bin"; do
        for input_root in "$install" "$doubled_install"; do
            : > "$root/operations"
            if FIXTURE_PROCESS_LIST="123456789 java -Dhome=$active_path" \
                    /bin/bash "$root/bin/clear.sh" -p "$input_root" </dev/null > "$root/output" 2>&1; then
                fail "a running path '$active_path' must block clearing '$input_root'"
            fi
            grep -Fq 'please stop it before clearing' "$root/output" || fail 'both spellings must report the active install'
            if grep -Eq '^(prompt|remove) ' "$root/operations"; then
                fail 'a running path must block every prompt and removal with either root spelling'
            fi
        done
    done
    unlink "$absolute_alias"
fi

# A running installation can use redundant separators inside its argument path.
repeated_server_path="$root//${install##*/}////${server##*/}/bin"
: > "$root/operations"
if FIXTURE_PROCESS_LIST="123456789 java -Dhome=$repeated_server_path" \
        /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1; then
    fail 'redundant interior slashes must still identify a running installation'
fi
grep -Fq "the directory '$server'" "$root/output" || fail 'the active real directory must be reported'
if grep -Eq '^(prompt|remove) ' "$root/operations"; then
    fail 'a running installation must be found before any prompt or removal'
fi

# Resolve child symlinks without limiting process matching to removal candidates.
server_alias="$install/hugegraph-current"
nested_alias="$install/hugegraph-current-bin"
parent_alias="$install/hugegraph-current-root"
mkdir "$server/bin"
ln -s "${server##*/}" "$server_alias"
ln -s "$server/bin" "$nested_alias"
ln -s "$install" "$parent_alias"
read_only_aliases=("$install/current install [test]" "$install/.current" "$install/..current")
for alias in "${read_only_aliases[@]}"; do ln -s "${server##*/}" "$alias"; done
for active_path in "$server_alias/bin" "$root/install alias/${server_alias##*/}/bin" \
                   "$nested_alias" "$parent_alias/${server##*/}/bin" "${read_only_aliases[@]}"; do
    : > "$root/operations"
    export FIXTURE_PROCESS_LIST="123456789 java -Dhome=$active_path"
    if /bin/bash "$root/bin/clear.sh" -p "$root/install alias" </dev/null > "$root/output" 2>&1; then
        fail "a running installation reached through '$active_path' must block clearing"
    fi
    grep -Fq "the directory '$root/install alias/${server##*/}'" "$root/output" ||
        fail 'a child alias must identify the active real directory candidate'
    if grep -Eq '^(prompt|remove) ' "$root/operations"; then
        fail 'child aliases must be checked before any prompt or removal'
    fi
    [[ -f "$server/sentinel" && -f "$studio/sentinel" ]] || fail 'alias preflight modified fixture data'
done
: > "$root/operations"
FIXTURE_PROCESS_LIST='' /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1
grep -Fq "prompt Remove directory '$server'" "$root/operations" || fail 'the idle installation must still be offered'
for alias in "${read_only_aliases[@]}"; do
    if grep -Fq -- "$alias" "$root/operations"; then fail 'a read-only alias became a removal candidate'; fi
done
for alias in "$server_alias" "$nested_alias" "$parent_alias" "${read_only_aliases[@]}"; do unlink "$alias"; done

# An unrelated alias whose name starts with an active-check alias is a different path.
short_alias="$install/current"
other_alias="$install/current-other"
plus_alias="$install/current+other"
ln -s "$server" "$short_alias"
ln -s "$root/unrelated" "$other_alias"
ln -s "$root/unrelated" "$plus_alias"
for inactive_path in "$other_alias" "$install///${other_alias##*/}/bin" \
                     "$plus_alias" "$install///${plus_alias##*/}/bin"; do
    : > "$root/operations"
    FIXTURE_PROCESS_LIST="123456789 java -Dhome=$inactive_path" \
        /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1 ||
        fail 'an unrelated longer alias must not block the idle installation'
    grep -Fq "prompt Remove directory '$server'" "$root/operations" || fail 'the idle installation must still be offered'
done

for arguments in "-Dhome=$short_alias" "-Dhome=$short_alias/bin" "-Dhome=$short_alias -Xmx1g" \
                 "-Dhome=$install///${short_alias##*/}/bin" \
                 "-cp $other_alias/lib:$short_alias:$other_alias/classes" \
                 "-Dold=$other_alias -Dhome=$short_alias"; do
    : > "$root/operations"
    if FIXTURE_PROCESS_LIST="123456789 java $arguments" /bin/bash "$root/bin/clear.sh" -p "$install" \
            </dev/null > "$root/output" 2>&1; then
        fail 'a complete running alias mention must still block clearing'
    fi
    grep -Fq "the directory '$server'" "$root/output" || fail 'a full alias match must identify its installation'
    if grep -Eq '^(prompt|remove) ' "$root/operations"; then
        fail 'a running alias must block every prompt and removal'
    fi
done
unlink "$short_alias"
unlink "$other_alias"
unlink "$plus_alias"

# A candidate link can be in active use even when there are no real directory candidates.
link_install="$root/link-only"
mkdir "$link_install"
live_link="$link_install/hugegraph-live"
mkdir "$root/unrelated/bin"
ln -s "$root/unrelated" "$live_link"
ln -s './hugegraph-live' "$link_install/current"
ln -s "$link_install/current/bin" "$link_install/child"
ln -s . "$link_install/current-root"
ln -s .. "$link_install/current-parent"
ln -s "$root/unrelated" "$link_install/independent"
ln -s "$root/missing-target" "$link_install/dangling"
for active_path in "$live_link" "$link_install///${live_link##*/}/bin" \
                   "$link_install/current/bin" "$link_install/child" \
                   "$link_install/current-root/hugegraph-live/bin" \
                   "$link_install/current-parent/link-only/hugegraph-live/bin"; do
    : > "$root/operations"
    if CLEAR_FIXTURE_INSTALL="$link_install" FIXTURE_PROCESS_LIST="123456789 java -Dhome=$active_path" \
            /bin/bash "$root/bin/clear.sh" -p "$link_install" </dev/null > "$root/output" 2>&1; then
        fail 'an active link-only installation must block clearing'
    fi
    grep -Fq "the directory '$live_link'" "$root/output" || fail 'the active link must be named'
    if grep -Eq '^(prompt|remove) ' "$root/operations"; then
        fail 'an active link must block every prompt and removal'
    fi
done
for independent_path in "$root/unrelated" "$link_install/independent/bin"; do
    : > "$root/operations"
    CLEAR_FIXTURE_INSTALL="$link_install" FIXTURE_PROCESS_LIST="123456789 java -Dhome=$independent_path" \
        /bin/bash "$root/bin/clear.sh" -p "$link_install" </dev/null > "$root/output" 2>&1 ||
        fail 'independent use of a link target must not block removal of its idle link'
    grep -Fq "prompt Remove directory '$live_link'" "$root/operations" || fail 'the idle link must still be offered'
done
[[ -L "$live_link" && -f "$root/unrelated/sentinel" ]] || fail 'the declined link and its target must survive'

cat > "$root/link-inspection-env" <<'LINK_INSPECTION_ENV'
readlink() {
    [[ "$1" != "$FIXTURE_UNREADABLE_LINK" ]] || return 1
    command readlink "$@"
}
LINK_INSPECTION_ENV
: > "$root/operations"
if BASH_ENV="$root/link-inspection-env" FIXTURE_UNREADABLE_LINK="$link_install/current" \
        CLEAR_FIXTURE_INSTALL="$link_install" FIXTURE_PROCESS_LIST='' \
        /bin/bash "$root/bin/clear.sh" -p "$link_install" </dev/null > "$root/output" 2>&1; then
    fail 'an unreadable alias chain must block clearing'
fi
grep -Fq 'Cannot inspect installation alias' "$root/output" || fail 'the unreadable chain must be reported'
if grep -Eq '^(prompt|remove) ' "$root/operations"; then
    fail 'an unreadable chain must block every prompt and removal'
fi

if [[ "$EUID" != 0 ]]; then
    guarded="$root/guarded"
    mkdir "$guarded"
    ln -s "$live_link" "$guarded/bridge"
    guarded_alias="$link_install/guarded-alias"
    ln -s "$guarded/bridge" "$guarded_alias"
    chmod 000 "$guarded"
    guard_status=0
    : > "$root/operations"
    CLEAR_FIXTURE_INSTALL="$link_install" FIXTURE_PROCESS_LIST="123456789 java -Dhome=$guarded_alias/bin" \
        /bin/bash "$root/bin/clear.sh" -p "$link_install" </dev/null > "$root/output" 2>&1 || guard_status=$?
    chmod 700 "$guarded"
    [[ "$guard_status" != 0 ]] || fail 'an unsearchable directory in an alias chain must block clearing'
    grep -Fq "Cannot inspect installation alias '$guarded_alias'" "$root/output" ||
        fail 'the unsearchable chain must be reported'
    if grep -Eq '^(prompt|remove) ' "$root/operations"; then
        fail 'an unsearchable chain must block every prompt and removal'
    fi
fi

mkdir "$link_install/hugegraph-idle"
: > "$root/operations"
if CLEAR_FIXTURE_INSTALL="$link_install" FIXTURE_PROCESS_LIST="123456789 java -Dhome=$link_install/child" \
        /bin/bash "$root/bin/clear.sh" -p "$link_install" </dev/null > "$root/output" 2>&1; then
    fail 'an active link chain must block even with idle real directory candidates'
fi
grep -Fq "the directory '$live_link'" "$root/output" || fail 'the link reached through the chain must be named'
if grep -Eq '^(prompt|remove) ' "$root/operations"; then
    fail 'an active link chain must block every prompt or removal'
fi

# Mock an unenterable final alias directory so these cases also run as root.
cat > "$root/alias-bash-env" <<'ALIAS_BASH_ENV'
cd() {
    if [[ "${1:-}" == -P && "${2:-}" == -- && "${3:-}" == "$CLEAR_FIXTURE_UNENTERABLE_ALIAS" ]]; then
        return 1
    fi
    builtin cd "$@"
}
ALIAS_BASH_ENV
cat > "$root/fakes/readlink" <<'FAKE_READLINK'
#!/bin/bash
[[ -f "$CLEAR_FIXTURE_ROOT/.clear-test-only" ]] || exit 97
if [[ "$#" == 2 && "$1" == -f && "$2" == "$CLEAR_FIXTURE_UNENTERABLE_ALIAS" ]]; then
    [[ -n "$CLEAR_FIXTURE_RESOLVED_ALIAS_TARGET" ]] || exit 1
    printf '%s\n' "$CLEAR_FIXTURE_RESOLVED_ALIAS_TARGET"
else
    exec /usr/bin/readlink "$@"
fi
FAKE_READLINK
chmod +x "$root/fakes/readlink"
unenterable_alias="$install/unenterable"
clear_with_unenterable_alias() {
    BASH_ENV="$root/alias-bash-env" CLEAR_FIXTURE_UNENTERABLE_ALIAS="$unenterable_alias" \
        CLEAR_FIXTURE_RESOLVED_ALIAS_TARGET="$1" FIXTURE_PROCESS_LIST="$2" \
        /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1
}

unrelated_directory="$root/unrelated directory "
mkdir "$unrelated_directory"
ln -s "$unrelated_directory" "$unenterable_alias"
: > "$root/operations"
clear_with_unenterable_alias "$unrelated_directory" "123456789 java -Dhome=$unenterable_alias" ||
    fail 'a resolved unrelated alias must not block the idle installation'
grep -Fq "prompt Remove directory '$server'" "$root/operations" || fail 'a related idle directory must still be offered'
unlink "$unenterable_alias"

ln -s "$server/bin" "$unenterable_alias"
for resolved_target in "$server/bin" '' "$unrelated_directory"; do
    : > "$root/operations"
    if clear_with_unenterable_alias "$resolved_target" "123456789 java -Dhome=$unenterable_alias"; then
        fail 'a running or unresolved alias must still block clearing'
    fi
    if [[ "$resolved_target" == "$server/bin" ]]; then
        grep -Fq "the directory '$server'" "$root/output" || fail 'the resolved running alias must be reported'
    else
        grep -Fq "Cannot resolve installation alias '$unenterable_alias'" "$root/output" ||
            fail 'a still unresolved alias must be reported'
    fi
    if grep -Eq '^(prompt|remove) ' "$root/operations"; then
        fail 'a running or unresolved alias must block every prompt and removal'
    fi
done
unlink "$unenterable_alias"
unlink "$root/fakes/readlink"

# An unreadable snapshot never implies the service has stopped, even with partial output.
unset FIXTURE_PROCESS_LIST
for mode in failed malformed; do
    : > "$root/operations"
    export FIXTURE_PS_MODE="$mode"
    if /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1; then
        fail "a $mode process snapshot should block clearing"
    fi
    grep -Fiq 'process list' "$root/output" || fail 'snapshot failure must be reported'
    if grep -Eq '^(prompt|remove) ' "$root/operations"; then
        fail 'snapshot failures must not prompt or remove'
    fi
done
unset FIXTURE_PS_MODE

# Darwin can expose the kernel task as PID 0 in an otherwise valid snapshot.
: > "$root/operations"
if ! FIXTURE_PROCESS_LIST='0 kernel_task' /bin/bash "$root/bin/clear.sh" -p "$install" \
        </dev/null > "$root/output" 2>&1; then
    fail 'a valid kernel task row should allow idle targets to be offered'
fi
grep -Fq "prompt Remove directory '$server'" "$root/operations" || fail 'PID 0 suppressed the idle installation prompt'

# Match ordinary processes even if their installation path or other arguments contain grep.
grep_install="$install/hugegraph-grep-fixture"
mkdir "$grep_install"
for process in "$CLEAR_TEST_PID java -Dhome=$studio/bin -Dlabel=grep" "123456789 java -Dhome=$grep_install/bin"; do
    : > "$root/operations"
    export FIXTURE_PROCESS_LIST="$process"
    if /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1; then
        fail 'grep in a process command must not hide a running installation'
    fi
    grep -Fq 'please stop it before clearing' "$root/output" || fail 'the running process must be reported'
    if grep -Eq '^(prompt|remove) ' "$root/operations"; then
        fail 'active processes containing grep must be found before any prompt or removal'
    fi
done
rmdir "$grep_install"

# The final argument may itself end in a space, including with a padded PID field.
trailing_space_install="$install/hugegraph-trailing "
mkdir "$trailing_space_install"
touch "$trailing_space_install/sentinel"
: > "$root/operations"
export FIXTURE_PROCESS_LIST=$'   123456789\tjava -Dhome='"$trailing_space_install"
if /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1; then
    fail 'a live installation with a trailing space must block clearing'
fi
grep -Fq "the directory '$trailing_space_install'" "$root/output" || fail 'the full active path must be reported'
if grep -Eq '^(prompt|remove) ' "$root/operations"; then
    fail 'a running installation with a trailing space must block every prompt and removal'
fi
[[ -f "$trailing_space_install/sentinel" ]] || fail 'the active directory must remain intact'

: > "$root/operations"
FIXTURE_PROCESS_LIST='' /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1
grep -Fq "prompt Remove directory '$trailing_space_install'" "$root/operations" ||
    fail 'an idle installation with a trailing space must still be offered'
unlink "$trailing_space_install/sentinel"
rmdir "$trailing_space_install"

# Model ps preserving an ordinary Chinese directory only when its UTF-8 locale is retained.
utf8_locale=''
for locale_name in C.UTF-8 en_US.UTF-8 zh_CN.UTF-8; do
    case "$(LC_ALL="$locale_name" locale charmap 2>/dev/null)" in
        UTF-8|UTF8) utf8_locale=$locale_name; break ;;
    esac
done
[[ -n "$utf8_locale" ]] || fail 'the fixture needs an installed UTF-8 locale'
unicode_dir="$install/hugegraph-中文目录"
mkdir "$unicode_dir"
export FIXTURE_PROCESS_LIST="123456789 java -Dhome=$unicode_dir/bin"
export FIXTURE_C_PROCESS_LIST="123456789 java -Dhome=$install/hugegraph-????/bin"
: > "$root/operations"
if LC_ALL="$utf8_locale" /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1; then
    fail 'a running installation with a Chinese path should block clearing in UTF-8'
fi
grep -Fq "the directory '$unicode_dir'" "$root/output" || fail 'the active Chinese path should be recognized'
if grep -Eq '^(prompt|remove) ' "$root/operations"; then
    fail 'finding the active Chinese installation must precede every prompt'
fi

: > "$root/operations"
if LC_ALL=C /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1; then
    fail 'C locale must not guess whether a Chinese path is idle'
fi
grep -Fq 'Use a UTF-8 locale' "$root/output" || fail 'locale failure must tell users how to proceed'
if grep -Eq '^(prompt|remove) ' "$root/operations"; then
    fail 'an uncheckable locale must block every prompt'
fi
unset FIXTURE_PROCESS_LIST FIXTURE_C_PROCESS_LIST

: > "$root/operations"
LC_ALL="$utf8_locale" /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1
grep -Fq "prompt Remove directory '$unicode_dir'" "$root/operations" || fail 'an idle Chinese path should be offered'
rmdir "$unicode_dir"

for unprintable in "$install/"$'hugegraph-tab\tpath' "$install/"$'hugegraph-newline\npath'; do
    mkdir "$unprintable"
    : > "$root/operations"
    if LC_ALL="$utf8_locale" /bin/bash "$root/bin/clear.sh" -p "$install" </dev/null > "$root/output" 2>&1; then
        fail 'a directory with a tab or newline must fail closed even in UTF-8'
    fi
    if grep -Eq '^(prompt|remove) ' "$root/operations"; then
        fail 'unprintable paths must block every prompt'
    fi
    rmdir "$unprintable"
done

# Archives and links can prompt even when no direct installation directory needs a process check.
prompt_root="$root/archives"
mkdir "$prompt_root"
touch "$prompt_root/hugegraph-idle.tar.gz"
unprintable_archive="$prompt_root/"$'hugegraph-newline\n.tar.gz'
unprintable_link="$prompt_root/"$'hugegraph-tab\t-link'
for unsafe_prompt in "$unprintable_archive" "$unprintable_link"; do
    if [[ "$unsafe_prompt" == "$unprintable_archive" ]]; then
        touch "$unsafe_prompt"
    else
        ln -s "$archive" "$unsafe_prompt"
    fi
    : > "$root/operations"
    if LC_ALL="$utf8_locale" CLEAR_FIXTURE_INSTALL="$prompt_root" \
            /bin/bash "$root/bin/clear.sh" -p "$prompt_root" > "$root/output" 2>&1 <<'ANSWERS'
y
y
ANSWERS
    then
        fail 'an archive or link with an unprintable path must stop clearing'
    fi
    grep -Fq 'Use a UTF-8 locale and printable paths' "$root/output" || fail 'unsafe prompt path must explain the limitation'
    [[ ! -s "$root/operations" ]] || fail 'an unsafe prompt path must block every prompt and removal'
    unlink "$unsafe_prompt"
done

# Preserve the root's trailing newline through both logical and physical normalization.
plain_root="$root/sibling"
newline_root="$plain_root"$'\n'
symlinked_root="$root/sibling alias"
mkdir -p "$plain_root/hugegraph-sibling" "$newline_root/hugegraph-newline"
touch "$plain_root/hugegraph-sibling/sentinel" "$newline_root/hugegraph-newline/sentinel"
ln -s "$newline_root" "$symlinked_root"
for input_root in "$newline_root" "$symlinked_root"; do
    : > "$root/operations"
    # The fake removal accepts the possible paths from the former implementation.
    fake_install=$plain_root
    if [[ "$input_root" == "$symlinked_root" ]]; then
        fake_install=$symlinked_root
    fi
    if LC_ALL="$utf8_locale" CLEAR_FIXTURE_INSTALL="$fake_install" /bin/bash "$root/bin/clear.sh" -p "$input_root" \
            > "$root/output" 2>&1 <<'ANSWERS'
y
ANSWERS
    then
        fail 'a trailing newline in the logical or physical installation root must stop clearing'
    fi
    grep -Fq 'Use a UTF-8 locale and printable paths' "$root/output" || fail 'unsafe root must explain the limitation'
    [[ ! -s "$root/operations" ]] || fail 'an unsafe root must not probe, prompt or remove'
    [[ -f "$plain_root/hugegraph-sibling/sentinel" && -f "$newline_root/hugegraph-newline/sentinel" ]] ||
        fail 'both real sibling directory fixtures must remain intact'
done

# With nothing active, decline the Server and archive and confirm the link and Studio.
: > "$root/operations"
unset FIXTURE_PROCESS_LIST
/bin/bash "$root/bin/clear.sh" -p "$install" > "$root/output" 2>&1 <<'ANSWERS'
n
n
y
y
ANSWERS
[[ $(grep -Fxc probe "$root/operations") == 1 ]] || fail 'read one process snapshot for all matching directories'
[[ $(grep -Fc "prompt Remove directory '$studio'" "$root/operations") == 1 ]] || fail 'Studio must prompt once'
[[ $(grep -Fc "remove $studio" "$root/operations") == 1 ]] || fail 'Studio must be removed once when confirmed'
grep -Fq "prompt Remove file '$archive'" "$root/operations" || fail 'a matching archive must prompt'
if grep -Fxq "remove $server" "$root/operations" || grep -Fxq "remove $archive" "$root/operations"; then
    fail 'declined targets must never reach removal'
fi
[[ ! -L "$link" && -f "$root/unrelated/sentinel" && -L "$install/hugegraph-dangling-link" ]] ||
    fail 'clearing the selected link must preserve its target and ignore a dangling link'

: > "$root/operations"
for invalid in "$root/missing" "$archive"; do
    if /bin/bash "$root/bin/clear.sh" -p "$invalid" </dev/null > "$root/output" 2>&1; then
        fail 'a missing or non-directory installation path must fail'
    fi
    grep -Fq "Package storage directory '$invalid' doesn't exist" "$root/output" || fail 'diagnostic must name bad path'
done
[[ ! -s "$root/operations" ]] || fail 'invalid install paths must not probe, prompt or remove'

# A literal relative '-' names its own install root even when OLDPWD exists.
dash_cwd="$root/dash cwd"
dash_install="$dash_cwd/-"
old_install="$root/old directory"
dash_candidate="$dash_install/hugegraph-selected"
old_candidate="$old_install/hugegraph-decoy"
mkdir -p "$dash_candidate" "$old_candidate"
touch "$dash_candidate/sentinel" "$old_candidate/sentinel"
printf '%s\n' 'OLDPWD=$CLEAR_FIXTURE_OLDPWD' > "$root/dash-bash-env"
: > "$root/operations"
if ! (
    cd "$dash_cwd"
    BASH_ENV="$root/dash-bash-env" CLEAR_FIXTURE_OLDPWD="$old_install" CLEAR_FIXTURE_INSTALL="$dash_install" \
        /bin/bash "$root/bin/clear.sh" -p -
) > "$root/output" 2>&1 <<'ANSWERS'
y
ANSWERS
then
    fail 'the relative dash must use the explicitly selected installation'
fi
[[ $(grep -Fxc "remove $dash_candidate" "$root/operations") == 1 ]] || fail 'only the selected fixture may remove'
if grep -Fq "$old_candidate" "$root/operations"; then
    fail 'OLDPWD must never be offered or removed'
fi
[[ -f "$dash_candidate/sentinel" && -f "$old_candidate/sentinel" ]] || fail 'both fixture sentinels must survive'

: > "$root/operations"
# An empty selection should succeed without probing, prompting or removing.
mkdir "$root/empty"
/bin/bash "$root/bin/clear.sh" -p "$root/empty" </dev/null > "$root/output" 2>&1
[[ ! -s "$root/operations" ]] || fail 'an empty candidate set must have no side effects'

# The installed command must not leave its own wrapper in the process snapshot.
wrapper_install="$root/wrapper-installs"
wrapper_bin="$wrapper_install/hugegraph-tools-fixture/bin"
mkdir -p "$wrapper_bin" "$wrapper_install/hugegraph-server-fixture"
cp "$scripts"/{hugegraph,clear.sh} "$wrapper_bin/"
cp "$root/bin/util.sh" "$wrapper_bin/"
: > "$root/operations"
if ! CLEAR_FIXTURE_INSTALL="$wrapper_install" /bin/bash -c 'export FIXTURE_WRAPPER_PID=$$; exec /bin/bash "$@"' \
        fixture "$wrapper_bin/hugegraph" clear -p "$wrapper_install" </dev/null > "$root/output" 2>&1; then
    fail 'the cleanup launcher blocked its own fixture'
fi
grep -Fq "prompt Remove directory '$wrapper_install/hugegraph-server-fixture'" "$root/operations" ||
    fail 'an idle installation should be offered through the launcher'

# The hosted Linux job requires this regression. Local runs may lack sudo or readable procfs.
if [[ -r /proc/$$/status && -x /usr/bin/sudo ]] &&
        /usr/bin/sudo -n /bin/bash -c '[[ "/proc/$PPID/exe" -ef /usr/bin/sudo ]]' 2>/dev/null; then
    sudo_install="$root/sudo-installs"
    sudo_bin="$sudo_install/hugegraph-tools-fixture/bin"
    sudo_launcher="$sudo_bin/hugegraph"
    sudo_server="$sudo_install/hugegraph-server-fixture"
    mkdir -p "$sudo_bin" "$sudo_server"
    cp "$scripts"/{hugegraph,clear.sh,util.sh} "$sudo_bin/"
    chmod +x "$sudo_launcher"
    touch "$sudo_bin/prompts" "$sudo_server/sentinel"
    cat >> "$sudo_bin/util.sh" <<'RECORD_SUDO_PROMPT'

read() {
    if [[ "$1" == -p ]]; then
        printf '%s\n' "$2" >> "$PWD/prompts"
    fi
    builtin read "$@"
}
RECORD_SUDO_PROMPT

    # The installed command is a candidate here, and sudo keeps its path in argv.
    if ! PATH=/usr/bin:/bin /usr/bin/sudo -n "$sudo_launcher" clear -p "$sudo_install" \
            > "$root/output" 2>&1 <<'ANSWERS'
n
n
ANSWERS
    then
        fail 'the waiting sudo launcher blocked its own fixture'
    fi
    grep -Fq "Remove directory '$sudo_server'" "$sudo_bin/prompts" ||
        fail 'an idle installation should be offered through sudo'
    [[ -f "$sudo_server/sentinel" ]] || fail 'the declined fixture must survive'

    # Only the independent sudo keeps the target path after exec. The FIFO
    # writer stays open through the scan, and timeout bounds fixture failures.
    : > "$sudo_bin/prompts"
    sudo_fifo="$root/sudo-fifo"
    sudo_ready="$root/sudo-ready"
    sudo_child_args="/usr/bin/timeout --foreground 120 /bin/cat $sudo_fifo"
    mkfifo "$sudo_fifo"
    exec 3<> "$sudo_fifo"
    PATH=/usr/bin:/bin /usr/bin/sudo -n /bin/bash -c \
        'printf "%s\n" "$$" > "$1"; exec /usr/bin/timeout --foreground 120 /bin/cat "$2" > /dev/null' fixture \
        "$sudo_ready" "$sudo_fifo" "$sudo_server/bin/hubble" 3>&- &
    sudo_fixture_pid=$!
    sudo_child_pid=
    for ((attempt = 0; attempt < 100; attempt++)); do
        if [[ -s "$sudo_ready" ]] && read -r sudo_child_pid < "$sudo_ready" &&
                [[ $(/bin/ps -ww -p "$sudo_child_pid" -o args=) == "$sudo_child_args" ]]; then
            break
        fi
        sleep 0.05
    done
    sudo_status=0
    sudo_fixture_ran=false
    if [[ "$sudo_child_pid" && $(/bin/ps -ww -p "$sudo_child_pid" -o args=) == "$sudo_child_args" &&
            $(/bin/ps -ww -p "$sudo_fixture_pid" -o args=) == *"$sudo_server/bin/hubble"* ]]; then
        PATH=/usr/bin:/bin /usr/bin/sudo -n "$sudo_launcher" clear -p "$sudo_install" \
            </dev/null > "$root/output" 2>&1 || sudo_status=$?
        if [[ $(/bin/ps -ww -p "$sudo_child_pid" -o args=) == "$sudo_child_args" &&
                $(/bin/ps -ww -p "$sudo_fixture_pid" -o args=) == *"$sudo_server/bin/hubble"* ]]; then
            sudo_fixture_ran=true
        fi
    fi
    exec 3>&-
    wait "$sudo_fixture_pid"
    [[ "$sudo_fixture_ran" == true ]] || fail 'the independent sudo fixture did not stay ready for the scan'
    [[ "$sudo_status" != 0 ]] || fail 'an independent sudo-wrapped process should block clearing'
    grep -Fq "Exist process corresponding to the directory '$sudo_server'" "$root/output" ||
        fail 'the independent process should identify its installation'
    [[ ! -s "$sudo_bin/prompts" && -f "$sudo_server/sentinel" ]] ||
        fail 'active fixtures must block before prompting or removing'

    # A shell ancestor is not an elevation monitor, even when launched with sudo.
    if PATH=/usr/bin:/bin /usr/bin/sudo -n /bin/bash -c '"$@"; status=$?; exit "$status"' fixture \
            "$sudo_launcher" clear -p "$sudo_install" </dev/null > "$root/output" 2>&1; then
        fail 'a non-sudo ancestor matching the installation should still block clearing'
    fi
    grep -Fq "Exist process corresponding to the directory '$sudo_install/hugegraph-tools-fixture'" "$root/output" ||
        fail 'the shell ancestor should identify its installation'
    [[ ! -s "$sudo_bin/prompts" ]] || fail 'a matching shell ancestor must block before prompting'
elif [[ "${TOOLS_CLEAR_REQUIRE_SUDO:-false}" == true ]]; then
    fail 'the Linux sudo test requires passwordless sudo and readable sudo ancestry in procfs'
else
    printf '%s\n' 'Skipped Linux sudo regression: passwordless sudo or readable sudo ancestry unavailable'
fi

printf '%s\n' 'Tools clear tests passed'
