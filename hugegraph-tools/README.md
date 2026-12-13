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
