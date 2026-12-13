# HugeGraph-Tools

HugeGraph-Tools is a customizable command line utility for deploying, managing and backing up/restoring graphs from HugeGraph database.

## Main Functions

- Deploy and clear HugeGraph-Server and HugeGraph-Studio automatically.
- Manage graphs and query with Gremlin from multiple HugeGraph databases easily.
- Backup/restore graph schema and graph data from/to HugeGraph databases conveniently, also support backup periodically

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
Use `migrate --keep-local-data` to retain the local backup after a successful restore, and verify the target data before
switching applications to it.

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

The `BackupRestoreTest` functional tests clear the `hugegraph` graph. Run them only against a disposable server instance, explicitly selected with `-Dtools.test.disposable=true`. This applies even when `tools.test.url` is set. Without that opt-in, these tests skip before creating a client. Their default backup path uses Hadoop's `file:///` filesystem; `tools.test.hdfs` can select a separate filesystem fixture.

`AuthRestoreTest` also requires `-Dtools.test.disposable=true`, with or without `tools.test.url`.
The entire class skips before connecting when the flag is absent or set to a value other than `true`.
On a disposable server, its restore tests create uniquely named users, groups, targets and related authorization records,
then attempt to remove those records during cleanup. The local `AuthRestoreSafetyTest` uses a loopback fixture and
runs without the flag.

## License

HugeGraph-Tools is licensed under Apache 2.0 License.
