# HugeGraph-Tools

HugeGraph-Tools is a customizable command line utility for deploying, managing and backing up/restoring graphs from HugeGraph database.

## Deploying legacy releases

`bin/hugegraph deploy -v 0.8 -p ./installation -m /path/to/trusted.sha256` verifies both the Server and
Studio archives before extracting either. Previously extracted installations are reused. Downloaded and cached
archives require verification.
Use an installation path that resolves without whitespace because the legacy launchers require it.

Use one SHA-256 entry per required archive in `sha256sum` format, with the exact archive basename.
Obtain these hashes from a trusted release record or a separately verified archive. A hash calculated from the
unverified download alone cannot establish its authenticity. These legacy GitHub releases have no published
digest in their release metadata. The default archives are hosted by `apache/hugegraph` and
`hugegraph/hugegraph-studio`. `-u` sets an HTTPS mirror prefix for both packages. Downloads use curl with
certificate verification and HTTPS redirects. The manifest is also required when a package is cached locally.

## Main Functions

- Deploy and clear HugeGraph-Server and HugeGraph-Studio automatically.
- Manage graphs and query with Gremlin from multiple HugeGraph databases easily.
- Backup/restore graph schema and graph data from/to HugeGraph databases conveniently, also support backup periodically

## Clearing installations

`hugegraph clear -p <install-dir>` offers top-level entries named `hugegraph*` for removal. Before prompting, it
checks one process-list snapshot for installation paths, including directory symlinks directly inside the selected
root. Hidden aliases and aliases with other names are only checked for running processes.
The scan also checks each directory link offered for removal and the top-level aliases that go through it,
including when the root contains only links.

On Linux, the scan skips the system `sudo` processes that directly launched the clear command when their executable
identity can be verified through `/proc`. With restricted process information it still checks those processes and
may report the launch itself as a match.

Stop the services and prevent them from restarting before clearing. The scan can miss processes whose arguments
omit the installation path, aliases outside the selected root or below its top level, and processes started after
the snapshot.

## Restore failures

If `restore` fails, keep the backup and compare it with the target schema and data.

- A `Failed to read` error can occur after earlier writes have succeeded. Check the target graph before retrying.
- If `restore` reports `The write outcome is unknown`, the server may have applied the write.
  For an index, run `task-list` on the target graph and wait for any matching build to finish.
- Vertex and edge batches use the configured retry policy. Check which records reached the graph
  even if a batch fails without the unknown write outcome message.

## Backup and migration failures

If a vertex or edge data page still fails after retries, backup fails and `migrate` does not start restoring the target.
Partial backup files and shard diagnostics are retained for inspection; use a new backup directory when retrying.
The backup directory and `--log` directory are independent; the latter defaults to `./logs`.
While a backup is running, the timeout and limit-exceeded shard reports show the latest failure in each category.
The `.jsonl` journals prefixed with that run's ID record every exhausted shard, one JSON object per line.
If a journal write fails and its partial line cannot be removed, that line may be incomplete. Later records start on a new line.
After the shard workers finish, each report contains all failures in its category in the `shards` array.
When the backup exits, it publishes its journals under the corresponding fixed `.jsonl` names.
Initialization clears the `_shards` files and previous regular timeout and limit-exceeded `.jsonl` files.
If a reserved journal name is a directory or a symbolic link, backup stops before clearing the old diagnostics.
Concurrent backups sharing `--log` keep separate active journals but share the fixed report and completed journal names.
Compare the report's `run_id` with the `run_id` in the journal entries before reading them as one run.
Before retrying, copy those diagnostics elsewhere or select a new `--log` directory as well as a new backup directory.
A forced stop can leave a run-prefixed journal or a `.tmp` file beginning with the shard report name.
Inspect and remove those files after all backups using that `--log` directory have stopped.
Migration requires a dedicated backup directory that is empty or does not exist yet. Use a different directory
for each migration, including retries. The `backup`, `dump`, `auth-backup`, and `migrate` commands reserve their
output directory exclusively on local filesystems and HDFS. Use separate `--log` paths for concurrent commands
with different output directories. Standalone writers release their marker when they finish. If a process is killed
and leaves a `.hugegraph-backup` marker, retry with a new directory. Migration keeps its backup and marker until
the target has returned to its previous graph mode. Use `migrate --keep-local-data` to retain them after a successful
migration. A retained backup can still be read by `restore`. Use `restore --clean` only on retained output with no
active writers. Verify the target data before switching applications to it.

- If the target is already in `LOADING` mode, migration stops before changing the mode or writing data. Wait for the
  Loader to finish, then retry with a new backup directory. The completed backup is still available for inspection.
- If restore fails before any schema or data write is attempted, migration tries to return the target to its prior
  mode and keeps the backup. A Server conflict when entering migration mode stops migration immediately and lets
  the Server continue managing active Loader ownership.
- Once a write has been attempted, a failed response can leave committed data. Migration leaves the target in its
  maintenance mode and keeps the backup. Keep the target out of application use. Verify the data or rebuild a
  disposable target from the retained backup before returning it to service.
- If mode reset fails, the command reports the expected prior mode and the retained backup path. Run
  `graph-mode-get` on the target to check its actual mode, then use `graph-mode-set -m <prior-mode>` after verifying
  the target. Supply the target URL, graph, and any credentials as global arguments to both commands.

## Verify a local backup before restoring

A backup of a graph without edges can omit edge files. If an edge file disappears in transit,
the receiving directory alone cannot tell these cases apart. Use the optional Python 3.8+ check
from a source checkout to compare file names, sizes and SHA-256 digests for plain or ZIP backups.

After a successful standalone backup, confirm the summary against the frozen source graph.
Record the inventory **at the source before copying**, outside the backup directory.
Keep the inventory separately and leave both directories unchanged during verification.

```bash
python3 hugegraph-tools/src/test/python/backup_inventory.py record /source/backup /records/backup.json
```

On the receiving host, check the copy before changing the target graph mode or starting restore.

```bash
python3 hugegraph-tools/src/test/python/backup_inventory.py check /received/backup /records/backup.json
```

An edge-only backup (`backup -t edge`) can finish successfully with an empty directory when the source has zero
edges. After confirming the backup succeeded and the source has zero edges, pass `--allow-empty` when recording
the inventory at the source. Copy the empty directory and use the same flag to check it against that inventory.

```bash
python3 hugegraph-tools/src/test/python/backup_inventory.py record /source/backup /records/backup.json --allow-empty
python3 hugegraph-tools/src/test/python/backup_inventory.py check /received/backup /records/backup.json --allow-empty
```

Stop on any nonzero exit and obtain a complete copy. Never recreate a missing inventory from
the received files. A matching inventory verifies the copy only. Check restored IDs, endpoints,
properties and index results against the source before serving traffic.

## Scheduled backups

`schedule-backup` publishes completed backups as `hugegraph-backup-yyMMddHHmm` under the graph's backup directory.
Only a successful backup rotates completed directories, always retaining the backup it just published.
Normal failures retain up to `--backup-num` marked `.hugegraph-backup-failed-*` directories per graph, in attempt
order and independently of completed backups. Copy any failed staging files you need for recovery before retrying.
Interrupted, unpublished or legacy unmarked staging directories require manual inspection and are excluded from rotation.
Scheduled backups use a separate `.hugegraph-backup-logs` directory for each graph. Copy the logs before retrying
if you need to retain them, since the next backup for the same graph can replace shard diagnostics.
Configure `HUGEGRAPH_PASSWORD` for authenticated backups and `HUGEGRAPH_TRUST_STORE_PASSWORD` for a
password-protected trust store in the launcher environment at runtime. For example, configure `bin/hugegraph`
to read these values from a file accessible only to the backup account. `schedule-backup` rejects both
password options. A setting provided only during registration is unavailable when cron runs the backup.
For a custom trust store or a new password on the bundled store, also pass its path with `--trust-store-file`.
Without a path, Tools uses the bundled trust store and its default password.
To migrate an existing schedule, configure its runtime credentials first. Then edit that cron entry to
remove each stored password option and its value while keeping its schedule and backup directory.
Any explicit password still in an older entry takes precedence over the runtime setting.
On ext filesystems, XFS, Btrfs, tmpfs, OverlayFS, APFS and HFS, scheduled backups can use an advisory lock through Linux
`flock` or Perl built with native `flock`. The operating system releases the lock after the launcher
and foreground backup both exit. File locks require a directory writable only by its owner and an owner-private
`.hugegraph-backup.lock` file. Leave the file in place. Shared, ACL-controlled or unclassified directories and installations without
these utilities use an atomic lock directory at the same path. Set
`HUGEGRAPH_BACKUP_LOCK_MODE=directory` in the runtime environment of every job sharing a directory across hosts or a
host and VM. Shared mounts can expose the same files without sharing advisory locks.

To remove a stale directory lock or change lock modes, pause every scheduled run using that directory and confirm
that the launchers and backup processes have exited. Then remove the empty directory or empty regular lock file.
The two lock types cannot coexist at that path. Older launchers use directory locks.

## Learn More

The [tools homepage](https://hugegraph.apache.org/docs/quickstart/hugegraph-tools/) contains more information about it. 

## Testing

Run the offline inventory tests with `python3 hugegraph-tools/src/test/python/test_backup_inventory.py`.

The `BackupRestoreTest` functional tests clear the `hugegraph` graph. Run them only against a disposable server instance, explicitly selected with `-Dtools.test.disposable=true`. This applies even when `tools.test.url` is set. Without that opt-in, these tests skip before creating a client. Their default backup path uses Hadoop's `file:///` filesystem; `tools.test.hdfs` can select a separate filesystem fixture.

`AuthRestoreTest` also requires `-Dtools.test.disposable=true`, with or without `tools.test.url`.
The entire class skips before connecting when the flag is absent or set to a value other than `true`.
On a disposable server, its restore tests create uniquely named users, groups, targets and related authorization records,
then attempt to remove those records during cleanup. The local `AuthRestoreSafetyTest` uses a loopback fixture and
runs without the flag.

## License

HugeGraph-Tools is licensed under Apache 2.0 License.
