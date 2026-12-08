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

## Learn More

The [tools homepage](https://hugegraph.apache.org/docs/quickstart/hugegraph-tools/) contains more information about it. 

## Testing

The `BackupRestoreTest` functional tests clear the `hugegraph` graph. Run them only against a disposable server instance, explicitly selected with `-Dtools.test.disposable=true`. This applies even when `tools.test.url` is set. Without that opt-in, these tests skip before creating a client. Their default backup path uses Hadoop's `file:///` filesystem; `tools.test.hdfs` can select a separate filesystem fixture.

## License

HugeGraph-Tools is licensed under Apache 2.0 License.
