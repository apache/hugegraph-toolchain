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

## Backup and migration failures

If a vertex or edge data page still fails after retries, backup fails and `migrate` does not start restoring the target.
Partial backup files and shard diagnostics are retained for inspection; use a new backup directory when retrying.
The backup directory and `--log` directory are independent; the latter defaults to `./logs`.
Initialization clears files ending in `_shards` from the selected log directory. Before retrying, copy those diagnostic
files elsewhere or select a new `--log` directory as well as a new backup directory.
Use `migrate --keep-local-data` to retain the local backup after a successful restore, and verify the target data before
switching applications to it.

## Learn More

The [tools homepage](https://hugegraph.apache.org/docs/quickstart/hugegraph-tools/) contains more information about it. 

## Testing

The `BackupRestoreTest` functional tests clear the `hugegraph` graph. Run them only against a disposable server instance, explicitly selected with `-Dtools.test.disposable=true`. This applies even when `tools.test.url` is set. Without that opt-in, these tests skip before creating a client. Their default backup path uses Hadoop's `file:///` filesystem; `tools.test.hdfs` can select a separate filesystem fixture.

## License

HugeGraph-Tools is licensed under Apache 2.0 License.
