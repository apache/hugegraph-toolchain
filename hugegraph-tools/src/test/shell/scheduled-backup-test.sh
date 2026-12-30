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
root=$(mktemp -d "${TMPDIR:-/tmp}/hugegraph-schedule-test.XXXXXX")
root=$(cd "$root" && pwd -P)
touch "$root/.schedule-test-only"
trap 'if [[ -f "$root/.schedule-test-only" ]]; then find "$root" -depth -delete; fi' EXIT

installation="$root/tools install"
mkdir "$installation" "$installation/bin" "$root/fakes" "$root/backups"
cp "$scripts"/{backup.sh,hugegraph,schedule-backup.sh,util.sh} "$installation/bin/"
# Model an installation whose launcher reads its runtime setting from a private file.
awk '
    $0 == "#export HUGEGRAPH_PASSWORD=" {
        print "if [[ -f \"$FAKE_ROOT/runtime-account-password\" ]]; then"
        print "    export HUGEGRAPH_PASSWORD=\"$(cat \"$FAKE_ROOT/runtime-account-password\")\""
        print "fi"
        next
    }
    $0 == "#export HUGEGRAPH_TRUST_STORE_PASSWORD=" {
        print "if [[ -f \"$FAKE_ROOT/runtime-trust-password\" ]]; then"
        print "    export HUGEGRAPH_TRUST_STORE_PASSWORD=\"$(cat \"$FAKE_ROOT/runtime-trust-password\")\""
        print "fi"
        next
    }
    { print }
' "$installation/bin/hugegraph" > "$root/configured-launcher"
mv "$root/configured-launcher" "$installation/bin/hugegraph"
export JAVA_HOME="$root/java %' home" JAVA_OPTIONS=-Xmx512m
mkdir -p "$JAVA_HOME/bin"
export FAKE_ROOT="$root" PATH="$root/fakes:$PATH"
export HUGEGRAPH_GRAPH=environment-default HUGEGRAPH_USERNAME='test user'
# An option value that contains --password must not suppress the runtime account password.
export HUGEGRAPH_TRUST_STORE_FILE="$root/trust --password *.jks"
unset HUGEGRAPH_URL HUGEGRAPH_PASSWORD HUGEGRAPH_TIMEOUT HUGEGRAPH_TRUST_STORE_PASSWORD HUGEGRAPH_BACKUP_LOCK_MODE

cat > "$root/fakes/crontab" <<'FAKE_CRON'
#!/bin/bash
case "$1" in
    -l) [[ ! -f "$FAKE_ROOT/job" ]] || cat "$FAKE_ROOT/job" ;;
    -)  cat > "$FAKE_ROOT/proposed-job"
        if [[ -n "$FAKE_CRON_FAILURE" ]]; then exit "$FAKE_CRON_FAILURE"; fi
        mv "$FAKE_ROOT/proposed-job" "$FAKE_ROOT/job" ;;
    *)  exit 99 ;;
esac
FAKE_CRON
cat > "$root/fakes/date" <<'FAKE_DATE'
#!/bin/bash
printf '%s\n' "${FAKE_BACKUP_TIMESTAMP:-2612031500}"
FAKE_DATE
cat > "$root/fakes/mkdir" <<'FAKE_MKDIR'
#!/bin/bash
/bin/mkdir "$@"
status=$?
if [[ "$#" == 1 && "$1" == "${FAKE_BACKUP_MKDIR_CANCEL:-}" ]]; then
    # Deliver cancellation while the launcher still waits for mkdir to return.
    kill -TERM "$PPID"
fi
exit "$status"
FAKE_MKDIR
cat > "$JAVA_HOME/bin/java" <<'FAKE_JAVA'
#!/bin/bash
while [[ $# -gt 0 && "$1" != org.apache.hugegraph.cmd.HugeGraphCommand ]]; do shift; done
[[ $# -gt 0 && -f "$FAKE_ROOT/.schedule-test-only" ]] || exit 98
shift
printf '%s\n' "$@" > "$FAKE_ROOT/args"
directory='' log=''
while (( $# > 0 )); do
    case "$1" in
        -d|--directory) directory=$2; shift ;;
        -l|--log) log=$2; shift ;;
        --graph|--user|--password|--url|--trust-store-file|--trust-store-password|-t) shift ;;
    esac
    shift
done
[[ "$directory" == "$FAKE_ROOT/backups/"* && -d "$directory" ]] || exit 97
[[ "$log" == "$FAKE_ROOT/"* ]] || exit 96
mkdir -p "$log"
printf '%s\n' "${FAKE_LOG_LABEL:-first graph}" > "$log/vertices_all_shards"
if [[ "${FAKE_EMPTY_BACKUP:-0}" != 1 ]]; then
    printf '%s\n' "${FAKE_BACKUP_TIMESTAMP:-2612031500}" > "$directory/propertykeys.zip"
fi
if [[ -n "${FAKE_INTERRUPT_STATE:-}" ]]; then
    printf '%s\n' "$$" > "$FAKE_INTERRUPT_STATE/ready"
    for (( i=0; i<200; i++ )); do
        [[ ! -e "$FAKE_INTERRUPT_STATE/release" ]] || break
        sleep 0.05
    done
    [[ -e "$FAKE_INTERRUPT_STATE/release" ]] || exit 98
    touch "$FAKE_INTERRUPT_STATE/finished"
fi
exit "${FAKE_BACKUP_STATUS:-0}"
FAKE_JAVA
chmod +x "$root/fakes/"* "$JAVA_HOME/bin/java"
[[ "$(command -v crontab)" == "$root/fakes/crontab" ]]

fail() {
    printf 'FAIL: %s\n' "$1" >&2
    exit 1
}

cancel_directory="$root/backups/acquisition-cancelled"
cancel_lock="$cancel_directory/.hugegraph-backup.lock"
mkdir "$cancel_directory"
for lock_contended in false true; do
    if [[ "$lock_contended" == true ]]; then
        mkdir "$cancel_lock"
    fi
    status=0
    FAKE_BACKUP_MKDIR_CANCEL="$cancel_lock" HUGEGRAPH_BACKUP_LOCK_MODE=directory \
        bash "$installation/bin/backup.sh" backup -t all -d "$cancel_directory" --backup-num 1 || status=$?
    [[ "$status" == 143 && ! -e "$root/args" ]] || fail 'cancellation during lock acquisition started a backup'
    if [[ "$lock_contended" == true ]]; then
        [[ -d "$cancel_lock" ]] || fail 'cancellation removed a contended lock'
    else
        [[ ! -e "$cancel_lock" ]] || fail 'cancellation left an acquired directory lock'
    fi
done

# Model how Cronie and Apple cron unescape a command before passing it to /bin/sh.
decode_cron() {
    local model=$1 command=$2 decoded='' byte next i
    for (( i=0; i < ${#command}; i++ )); do
        byte=${command:i:1}
        next=${command:i+1:1}
        if [[ "$byte" == '\' && -n "$next" ]]; then
            if [[ "$next" != '%' && ( "$model" == cronie || "$next" != '\' ) ]]; then
                decoded+='\'
            fi
            decoded+="$next"
            ((i+=1))
        elif [[ "$byte" == '%' ]]; then
            return 1
        else
            decoded+="$byte"
        fi
    done
    printf '%s' "$decoded"
}

graph="graph name %'"
register_account_secret='synthetic registration-only account password'
register_trust_secret='synthetic registration-only trust password'
runtime_account_secret='literal schedule-backup \\path\\% \% $(printf unexpected)'
rotated_account_secret='synthetic rotated account password %\'
runtime_trust_secret='synthetic runtime trust password \\%'
tools="$installation/bin/hugegraph"
for secret_option in --trust-store-password --password; do
    if bash "$tools" --graph secret-option "$secret_option" "$register_account_secret" schedule-backup \
            -d "$root/backups" > "$root/secret-option-error" 2>&1; then
        fail "explicit $secret_option was accepted into a scheduled job"
    fi
    [[ ! -e "$root/job" && ! -e "$root/backups/secret-option" ]] || fail 'secret rejection had a side effect'
    if grep -Fq -- "$register_account_secret" "$root/secret-option-error"; then fail 'secret echoed in an error'; fi
done
HUGEGRAPH_PASSWORD="$register_account_secret" HUGEGRAPH_TRUST_STORE_PASSWORD="$register_trust_secret" \
bash "$tools" --graph "$graph" --url 'https://localhost:8080' schedule-backup \
    --directory "$root/backups" --interval '*/2 * * * *' --backup-num 2 2> "$root/registration-warning"
grep -Fq 'Scheduled backups read the account password from the launcher environment at runtime.' \
    "$root/registration-warning" || fail 'registration did not explain runtime account configuration'
grep -Fq 'Scheduled backups read the trust-store password from the launcher environment at runtime.' \
    "$root/registration-warning" || fail 'registration did not explain runtime trust-store configuration'
for register_secret in "$register_account_secret" "$register_trust_secret"; do
    if grep -Fq -- "$register_secret" "$root/registration-warning" "$root/job"; then
        fail 'registration secret was written to crontab or a warning'
    fi
done
read -r minute hour day month weekday cron_command < "$root/job"
[[ "$minute $hour $day $month $weekday" == '*/2 * * * *' ]] || fail 'cron interval'
[[ "$cron_command" != *"'--password'"* && "$cron_command" != *"'--trust-store-password'"* ]] ||
    fail 'a password option was persisted in crontab'
bash "$tools" --graph no-trust-password schedule-backup -d "$root/backups" 2> "$root/no-registration-warning"
[[ ! -s "$root/no-registration-warning" ]] || fail 'registration warned without a configured password'
(
    umask 077
    printf '%s\n' "$runtime_account_secret" > "$root/runtime-account-password"
    printf '%s\n' "$runtime_trust_secret" > "$root/runtime-trust-password"
)
job=$(decode_cron cronie "$cron_command") || fail 'unescaped percent in Cronie'
apple_job=$(decode_cron apple "$cron_command") || fail 'unescaped percent in Apple cron'
[[ "$apple_job" == "$job" ]] || fail 'cron implementations reconstructed different commands'

backup_root="$root/backups/$graph"
old="$backup_root/hugegraph-backup-2412010000"
recent="$backup_root/hugegraph-backup-2412020000"
finished="$backup_root/hugegraph-backup-2612031500"
unrelated="$backup_root/hugegraph-backup-2412040000 manual"
regular="$backup_root/hugegraph-backup-2412050000"
link="$backup_root/hugegraph-backup-2412060000"
mkdir "$old" "$recent" "$unrelated" "$root/symlink-target"
touch "$regular" "$root/symlink-target/keep"
ln -s "$root/symlink-target" "$link"

status=0
FAKE_BACKUP_STATUS=37 /bin/sh -c "$job" || status=$?
[[ "$status" == 37 ]] || fail 'backup exit code was lost'
[[ -d "$old" && -d "$recent" && ! -e "$finished" ]] || fail 'failed run rotated or published backups'
shopt -s nullglob
partials=("$backup_root"/.hugegraph-backup-failed-*-2612031500)
[[ "${#partials[@]}" == 1 && -f "${partials[0]}/data/propertykeys.zip" ]] || fail 'partial output was lost'
temporary_directory=$(tail -n 1 "$root/args")
[[ "$temporary_directory" == "$backup_root"/.hugegraph-backup-2612031500.partial.*/data/ ]] ||
    fail 'backup did not write to temporary staging'
printf '%s\n' --password "$runtime_account_secret" --trust-store-password "$runtime_trust_secret" \
    --graph "$graph" --url 'https://localhost:8080' \
    --user "$HUGEGRAPH_USERNAME" --trust-store-file "$HUGEGRAPH_TRUST_STORE_FILE" \
    backup -t all --log "$backup_root/.hugegraph-backup-logs" \
    -d "$temporary_directory" > "$root/expected-args"
diff -u "$root/expected-args" "$root/args"

printf '%s\n' "$rotated_account_secret" > "$root/runtime-account-password"
/bin/sh -c "$apple_job"
[[ "$(grep -Fxc -- '--password' "$root/args")" == 1 ]] &&
    grep -Fxq -- "$rotated_account_secret" "$root/args" || fail 'an old cron command did not read the rotated password'
[[ ! -e "$old" && -d "$recent" && -f "$finished/propertykeys.zip" ]] || fail 'successful retention'
[[ -d "$unrelated" && -f "$regular" && -L "$link" && -f "$root/symlink-target/keep" ]] ||
    fail 'retention affected paths other than completed backup directories'
[[ -f "${partials[0]}/data/propertykeys.zip" ]] || fail 'retention counted an incomplete backup'
after_rotation=("$backup_root"/.hugegraph-backup-2612031500.partial.*)
[[ "${#after_rotation[@]}" == 0 ]] || fail 'successful staging directory was left behind'
cp "$root/args" "$root/last-args"
if /bin/sh -c "$job"; then fail 'same minute overwrote an existing backup'; fi
diff -u "$root/last-args" "$root/args"

legacy="$root/backups/legacy-lock"
mkdir -p "$legacy/.hugegraph-backup.lock"
if bash "$installation/bin/backup.sh" --graph legacy-lock backup -t all -d "$legacy" --backup-num 1; then
    fail 'backup did not respect a legacy lock directory'
fi
[[ -d "$legacy/.hugegraph-backup.lock" ]] || fail 'backup removed a legacy lock directory'
diff -u "$root/last-args" "$root/args"
rmdir "$legacy/.hugegraph-backup.lock"
ln -s "$root/lock-symlink-target" "$legacy/.hugegraph-backup.lock"
if bash "$installation/bin/backup.sh" --graph legacy-lock backup -t all -d "$legacy" --backup-num 1; then
    fail 'backup accepted a symlink as a lock'
fi
[[ -L "$legacy/.hugegraph-backup.lock" && ! -e "$root/lock-symlink-target" ]] ||
    fail 'backup changed the lock symlink or its target'

if bash "$tools" --graph '../outside' schedule-backup -d "$root/backups"; then
    fail 'graph directory escaped the configured root'
fi
[[ ! -e "$root/outside" ]] || fail 'graph traversal created a directory'

shared="$root/backups/shared-lock"
mkdir "$shared"
chmod g+w "$shared"
bash "$installation/bin/backup.sh" --graph shared-lock \
    backup -t all -d "$shared" --backup-num 1
[[ -f "$shared/hugegraph-backup-2612031500/propertykeys.zip" &&
    ! -e "$shared/.hugegraph-backup.lock" ]] || fail 'directory-mode backup did not release its lock'
: > "$shared/.hugegraph-backup.lock"
if HUGEGRAPH_BACKUP_LOCK_MODE=directory FAKE_BACKUP_TIMESTAMP=2612031501 \
    bash "$installation/bin/backup.sh" --graph shared-lock backup -t all -d "$shared" --backup-num 1; then
    fail 'directory mode bypassed the persistent advisory lock file'
fi
[[ -f "$shared/.hugegraph-backup.lock" ]] || fail 'directory mode removed the advisory lock file'

if [[ "$(uname -s)" == Linux ]] && command -v setfacl >/dev/null; then
    acl_root="$root/backups/default-acl"
    mkdir -m 700 "$acl_root"
    if setfacl -m d:g::r-x "$acl_root" 2>/dev/null; then
        for timestamp in 2612031500 2612031501; do
            FAKE_BACKUP_TIMESTAMP="$timestamp" bash "$installation/bin/backup.sh" --graph default-acl \
                backup -t all -d "$acl_root" --backup-num 2
            [[ -f "$acl_root/hugegraph-backup-$timestamp/propertykeys.zip" &&
                ! -e "$acl_root/.hugegraph-backup.lock" ]] || fail 'default ACL did not use directory locking'
        done
    fi
fi

if bash "$tools" --graph invalid-count schedule-backup -d "$root/backups" --backup-num 0; then
    fail 'invalid retention count was accepted'
fi
[[ ! -e "$root/backups/invalid-count" ]] || fail 'invalid schedule left a directory'
if bash "$tools" --graph line-break --user $'two\nlines' schedule-backup -d "$root/backups"; then
    fail 'a line break was written to crontab'
fi
[[ ! -e "$root/backups/line-break" ]] || fail 'invalid cron arguments left a directory'
status=0
FAKE_CRON_FAILURE=11 bash "$tools" --graph cron-failure schedule-backup \
    -d "$root/backups" 2> "$root/failed-registration" || status=$?
[[ "$status" == 11 && ! -e "$root/backups/cron-failure" ]] || fail 'cron failure could not be retried'
if grep -Fq 'launcher environment at runtime' "$root/failed-registration"; then
    fail 'failed registration emitted a runtime configuration notice'
fi

mkdir "$installation/relative backups"
bash "$tools" schedule-backup -d 'relative backups' --interval 0 4 '*' '*' '*'
[[ -d "$installation/relative backups/$HUGEGRAPH_GRAPH" ]] || fail 'relative directory or default graph'
read -r minute hour day month weekday cron_command < <(tail -n 1 "$root/job")
[[ "$minute $hour $day $month $weekday" == '0 4 * * *' ]] || fail 'separate cron fields'
[[ "$cron_command" == *"'--graph' '$HUGEGRAPH_GRAPH'"* ]] || fail 'configured default graph was lost'

bash "$tools" --graph second-graph schedule-backup -d "$root/backups" --backup-num 1
read -r minute hour day month weekday cron_command < <(tail -n 1 "$root/job")
second_job=$(decode_cron apple "$cron_command") || fail 'second cron command'
second="$root/backups/second-graph"
mkdir "$second/hugegraph-backup-2412010000"
status=0
FAKE_LOG_LABEL='second graph' FAKE_EMPTY_BACKUP=1 /bin/sh -c "$second_job" || status=$?
[[ "$status" != 0 && -d "$second/hugegraph-backup-2412010000" && ! -e "$second/hugegraph-backup-2612031500" ]] ||
    fail 'zero exit without files published or rotated backups'
[[ "$(cat "$backup_root/.hugegraph-backup-logs/vertices_all_shards")" == 'first graph' ]] ||
    fail 'the other graph removed the first graph diagnostics'
[[ "$(cat "$second/.hugegraph-backup-logs/vertices_all_shards")" == 'second graph' ]] ||
    fail 'the second graph did not retain its own diagnostics'

bash "$tools" --graph failure-retention schedule-backup -d "$root/backups" --backup-num 2
read -r minute hour day month weekday cron_command < <(tail -n 1 "$root/job")
failure_job=$(decode_cron cronie "$cron_command") || fail 'failure retention cron command'
failure_root="$root/backups/failure-retention"
unmarked="$failure_root/.hugegraph-backup-2401010000.partial.legacy"
completed="$failure_root/hugegraph-backup-2412010000"
partial_symlink="$failure_root/.hugegraph-backup-failed-0000000000000000-2401020000"
mkdir -p "$completed" "$unmarked/data"
printf '%s\n' 'recoverable completed backup' > "$completed/propertykeys.zip"
printf '%s\n' 'recoverable staging data' > "$unmarked/data/propertykeys.zip"
touch "$root/symlink-target/.hugegraph-backup-failed"
ln -s "$root/symlink-target" "$partial_symlink"
for failure_time in 2612041500 2612031500 2612021500; do
    status=0
    FAKE_BACKUP_STATUS=37 FAKE_BACKUP_TIMESTAMP="$failure_time" /bin/sh -c "$failure_job" || status=$?
    [[ "$status" == 37 ]] || fail 'rotating earlier partials changed the backup exit code'
done
kept_failures=()
for current_failure in "$failure_root"/.hugegraph-backup-*; do
    if [[ ! -L "$current_failure" && -f "$current_failure/.hugegraph-backup-failed" ]]; then
        kept_failures+=("$(cat "$current_failure/data/propertykeys.zip")")
    fi
done
[[ "${#kept_failures[@]}" == 2 && " ${kept_failures[*]} " == *' 2612031500 '* &&
    " ${kept_failures[*]} " == *' 2612021500 '* ]] ||
    fail 'partial retention did not keep the two latest attempts after successive clock reversals'
[[ "$(cat "$completed/propertykeys.zip")" == 'recoverable completed backup' &&
    "$(cat "$unmarked/data/propertykeys.zip")" == 'recoverable staging data' &&
    -L "$partial_symlink" && -f "$root/symlink-target/keep" ]] ||
    fail 'failed backup rotation touched a completed backup, unmarked staging or symlink'

# A successful run must preserve its new backup even if the clock moves backwards.
mkdir "$second/hugegraph-backup-2612041500"
FAKE_BACKUP_TIMESTAMP=2401010000 /bin/sh -c "$second_job"
retained=("$second"/hugegraph-backup-*)
[[ "${#retained[@]}" == 1 && -f "$second/hugegraph-backup-2401010000/propertykeys.zip" ]] ||
    fail 'retention discarded the current backup when the clock moved backwards'

(
    bash "$tools" --graph interrupted schedule-backup -d "$root/backups" --backup-num 1
    read -r minute hour day month weekday cron_command < <(tail -n 1 "$root/job")
    interrupted_job=$(decode_cron apple "$cron_command") || fail 'interrupted cron command'
    interrupted_root="$root/backups/interrupted"
    state="$root/interrupted-process"
    mkdir "$state"
    worker=''
    trap 'touch "$state/release"; if [[ -n "$worker" ]]; then wait "$worker" || true; fi' EXIT
    FAKE_INTERRUPT_STATE="$state" bash "$installation/bin/backup.sh" --graph interrupted \
        backup -t all -d "$interrupted_root" --backup-num 1 &
    worker=$!
    for (( i=0; i<100; i++ )); do
        [[ ! -s "$state/ready" ]] || break
        sleep 0.05
    done
    [[ -s "$state/ready" ]] || fail 'backup child did not reach the interrupt fixture'
    kill -TERM "$worker"
    child=$(cat "$state/ready")
    kill -0 "$child" || fail 'fixture child exited before testing the locked retry'
    if /bin/sh -c "$interrupted_job"; then fail 'retry started while the interrupted child was live'; fi
    touch "$state/release"
    status=0
    wait "$worker" || status=$?
    worker=''
    [[ "$status" == 143 && -f "$state/finished" ]] || fail 'interruption did not preserve TERM exit'
    interrupted=("$interrupted_root"/.hugegraph-backup-2612031500.partial.*)
    [[ "${#interrupted[@]}" == 1 && -f "${interrupted[0]}/data/propertykeys.zip" &&
        ! -e "${interrupted[0]}/.hugegraph-backup-failed" ]] || fail 'interrupted staging was marked or lost'

    # A catchable interruption releases the lock when the foreground child exits.
    status=0
    FAKE_BACKUP_STATUS=255 /bin/sh -c "$interrupted_job" || status=$?
    [[ "$status" == 255 && -f "${interrupted[0]}/data/propertykeys.zip" ]] ||
        fail 'retry did not preserve the interrupted staging'
    failures=("$interrupted_root"/.hugegraph-backup-failed-*-2612031500)
    [[ "${#failures[@]}" == 1 && -f "${failures[0]}/.hugegraph-backup-failed" ]] ||
        fail 'normal Java failure on retry was not recorded'

    status=0
    FAKE_BACKUP_STATUS=143 FAKE_BACKUP_TIMESTAMP=2612041500 /bin/sh -c "$interrupted_job" || status=$?
    signal_staging=("$interrupted_root"/.hugegraph-backup-2612041500.partial.*)
    [[ "$status" == 143 && "${#signal_staging[@]}" == 1 &&
        ! -e "${signal_staging[0]}/.hugegraph-backup-failed" &&
        -f "${failures[0]}/.hugegraph-backup-failed" ]] ||
        fail 'signal exit was counted as a normal failed backup'
    touch "$state/recovery-checked"
)
[[ -f "$root/interrupted-process/recovery-checked" ]] || fail 'interruption recovery checks did not finish'

(
    killed_root="$root/backups/killed"
    state="$root/killed-process"
    mkdir "$killed_root" "$state"
    ln -s "$killed_root" "$root/killed-alias"
    opts=(--graph killed backup -t all)
    runner="$installation/bin/backup.sh"
    trap 'touch "$state/release"' EXIT
    FAKE_INTERRUPT_STATE="$state" bash "$runner" "${opts[@]}" -d "$killed_root" --backup-num 1 &
    worker=$!
    for (( i=0; i<100; i++ )); do
        [[ ! -s "$state/ready" ]] || break
        sleep 0.05
    done
    [[ -s "$state/ready" ]] || fail 'backup child did not reach the SIGKILL fixture'
    kill -KILL "$worker"
    status=0
    wait "$worker" || status=$?
    [[ "$status" == 137 ]] || fail 'the launcher did not exit via SIGKILL'
    kill -0 "$(cat "$state/ready")" || fail 'SIGKILL unexpectedly stopped the foreground backup'
    if bash "$runner" "${opts[@]}" -d "$root/killed-alias" --backup-num 1; then
        fail 'retry through an alias ran while the orphaned backup was live'
    fi
    if mkdir "$killed_root/.hugegraph-backup.lock" 2>/dev/null; then
        fail 'a legacy launcher could acquire the same directory'
    fi
    touch "$state/release"
    for (( i=0; i<100; i++ )); do
        [[ ! -e "$state/finished" ]] || break
        sleep 0.05
    done
    [[ -e "$state/finished" ]] || fail 'orphaned backup did not finish'
    for (( i=0; i<30; i++ )); do
        if bash "$runner" "${opts[@]}" -d "$killed_root" --backup-num 1 > "$state/retry.log" 2>&1; then
            break
        fi
        sleep 0.05
    done
    [[ -f "$killed_root/hugegraph-backup-2612031500/propertykeys.zip" ]] ||
        fail 'retry after the orphaned backup exited was blocked'
    killed_staging=("$killed_root"/.hugegraph-backup-2612031500.partial.*/)
    [[ "${#killed_staging[@]}" == 1 && -f "${killed_staging[0]}data/propertykeys.zip" ]] ||
        fail 'retry discarded the orphaned backup staging'
    [[ "$(ls -ld "$killed_root/.hugegraph-backup.lock")" == '-rw-------'* &&
        ! -s "$killed_root/.hugegraph-backup.lock" ]] || fail 'backup did not leave a private empty coordination file'
)

mkdir "$root/backups/explicit-log"
direct_secret='synthetic direct trust password'
direct_account_secret='synthetic direct account password \%'
# The Java CLI permits abbreviated globals before a canonical password option.
bash "$installation/bin/backup.sh" --graph explicit-log --throw-m true --user "$HUGEGRAPH_USERNAME" \
    --password "$direct_account_secret" --trust-store-file "$HUGEGRAPH_TRUST_STORE_FILE" \
    --trust-store-password "$direct_secret" \
    backup -t all -l "$root/custom logs" \
    --directory "$root/backups/explicit-log" --backup-num 1
[[ -f "$root/custom logs/vertices_all_shards" && ! -e "$root/backups/explicit-log/.hugegraph-backup-logs" ]] ||
    fail 'explicit log directory was overridden'
[[ "$(grep -Fxc -- '--trust-store-password' "$root/args")" == 1 ]] &&
    grep -Fxq -- "$direct_secret" "$root/args" || fail 'direct backup was overridden by the runtime setting'
[[ "$(grep -Fxc -- '--password' "$root/args")" == 1 ]] &&
    grep -Fxq -- "$direct_account_secret" "$root/args" || fail 'direct backup did not keep its explicit account password'
if grep -Fq -e "'--password'" -e "'--trust-store-password'" "$root/job"; then
    fail 'a scheduled job persisted a password option'
fi

printf '%s\n' 'Scheduled backup checks passed'
