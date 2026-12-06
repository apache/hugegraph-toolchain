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
Initialization clears files ending in `_shards` from the selected log directory. Before retrying, copy those diagnostic
files elsewhere or select a new `--log` directory as well as a new backup directory.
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
To migrate an existing schedule, configure its runtime credentials first. Then edit that cron entry to
remove each stored password option and its value while keeping its schedule and backup directory.
Any explicit password still in an older entry takes precedence over the runtime setting.
On HUP, INT or TERM, the launcher waits for the foreground backup to exit before releasing its lock. If the launcher
is forcibly stopped before it can confirm the backup exited, `.hugegraph-backup.lock` remains. Pause scheduled runs
for that graph and confirm every backup process using the graph directory has exited before removing the empty lock
directory and resuming.

## Learn More

The [tools homepage](https://hugegraph.apache.org/docs/quickstart/hugegraph-tools/) contains more information about it. 

## Testing

The `BackupRestoreTest` functional tests clear the `hugegraph` graph. Run them only against a disposable server instance, explicitly selected with `-Dtools.test.disposable=true`. This applies even when `tools.test.url` is set. Without that opt-in, these tests skip before creating a client. Their default backup path uses Hadoop's `file:///` filesystem; `tools.test.hdfs` can select a separate filesystem fixture.

## License

HugeGraph-Tools is licensed under Apache 2.0 License.
