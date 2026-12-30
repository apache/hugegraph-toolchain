# Vermeer as the default OLAP entry

When Hubble confirms Vermeer is available for the session, the **OLAP
Whole-graph Compute** sidebar offers these 19 Vermeer forms. The IDs are the values accepted by
Hubble's direct Vermeer adapter for `compute.algorithm`.

| Group | Algorithm | ID |
| --- | --- | --- |
| Importance | PageRank | `pagerank` |
| Importance | PersonalPageRank | `ppr` |
| Importance | Degree Centrality | `degree` |
| Importance | Closeness Centrality | `closeness_centrality` |
| Importance | Betweenness Centrality | `betweenness_centrality` |
| Communities | Weakly Connected Components | `wcc` |
| Communities | Strongly Connected Components | `scc` |
| Communities | Label Propagation (LPA) | `lpa` |
| Communities | Louvain | `louvain` |
| Communities | Louvain Weighted | `louvain_weighted` |
| Communities | K-Core | `kcore` |
| Communities | SLPA | `slpa` |
| Structure | Triangle Count | `triangle_count` |
| Structure | Clustering Coefficient | `clustering_coefficient` |
| Structure | Single-Source Shortest Paths (SSSP) | `sssp` |
| Structure | Depth | `depth` |
| Structure | Cycle Detection | `cycle_detection` |
| Structure | K-out (Vermeer) | `kout` |
| Structure | Jaccard (Vermeer) | `jaccard` |

## Deployment and graph readiness

To submit a direct Vermeer task, configure `vermeer.url` and `pd.enabled=true`,
use a Master and ready Workers that support the selected algorithm, and load the
selected graph into Vermeer. In authenticated mode, Hubble requires a HugeGraph
super administrator and graph read access. If the Master uses token authentication,
configure its separate service token. See the
[connection and task contracts](vermeer-development.md#connection-and-task-contracts)
for service permissions and the token file.

An available service enables the Vermeer catalog. Running a form also requires a
loaded graph and any required parameters. Readiness covers Workers in the service
identity's Vermeer space. Algorithm availability depends on the deployed build. The direct adapter rejects custom property filters for Cycle Detection
and custom edge-weight properties for Louvain Weighted until loaded properties can
be verified.

Vermeer algorithm links point to Vermeer documentation. Interactive traversal
links keep their API-specific references. Task labels identify the backend.

## Upgrade notes for existing Computer deployments

When the capability check confirms that Vermeer is disabled or unavailable for
this session, Hubble checks Computer for the selected graph. If Computer is
available, open the collapsed **Computer compatibility** entry to select one of
its algorithms. The compatibility entry includes the Computer configuration link.
A pending or failed Vermeer capability check can also explain why the sidebar
is waiting or shows an error.

Expansion applies to the current graph and page visit. Changing the graph,
GraphSpace, or engine, leaving the page, or reloading requires a new opt-in.
Computer deployments can continue to use their existing graph data and backend.

### Computer resources in a named GraphSpace

For a GraphSpace other than `DEFAULT`, Hubble sets `k8s.master_cpu` and
`k8s.worker_cpu` to `1` in the Computer request. It sets the master and worker
memory requests and limits to `5Gi`, replacing any values provided for those
keys. The form's legacy `k8s.computer_cpu` field is sent separately. Check the
Computer deployment for which options it honors and what Kubernetes allocates.
For `DEFAULT`, Hubble passes the submitted parameters through without these
presets.

## Manual browser checks

The optional `vermeer_first_browser.cjs` runner captures the behavior of the
earlier Vermeer-first interface with API fixtures. Its assertions include the
older exclusion of Louvain, which matches the Hubble catalog at
`72d0b226ec3773d03b4818548deee6b7ebc5295f`. Use a checkout of that revision to
reproduce the fixture checks. For live PageRank verification, see the development guide's
[browser verification](vermeer-development.md#browser-verification).

To reproduce, start the frontend with `node node_modules/vite/bin/vite.js --port 3004`
from `hubble-fe`, then run from the repository root:

```sh
node hugegraph-hubble/hubble-dist/assembly/travis/vermeer_first_browser.cjs
```

The runner writes screenshots and its report to `/tmp/hubble-vermeer-first-evidence`.
`HUBBLE_UI_BASE` and `HUBBLE_UI_EVIDENCE_DIR` override the frontend URL and output
directory. Shared browser discovery honors `--chromium-executable`,
`PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH` and `CHROME_PATH`; `CHROMIUM_PATH` remains a
legacy alias. `PLAYWRIGHT_NODE_MODULES` selects an external Playwright install;
otherwise the managed browser or platform defaults are used. The report records
the checked-out commit.
