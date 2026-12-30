# Hubble HTTP schema creation and query timeouts

Hubble API bodies differ from Server API bodies. The Hubble prefix is
`/api/v1.3/graphspaces/{space}/graphs/{graph}`.

## Create a vertex label

After logging in and retaining the Hubble session cookie, submit:

```json
{
  "name": "http_demo_person",
  "id_strategy": "AUTOMATIC",
  "properties": []
}
```

Use `POST {prefix}/schema/vertexlabels`. `style` and `open_label_index` are
optional in builds containing [Toolchain #859](https://github.com/apache/hugegraph-toolchain/pull/859).
Missing or null vertex styles use the same name-based palette as labels created outside Hubble, displaying `~id`;
missing or null `open_label_index` enables the label index. An explicit `false`
is preserved. The same optional-field defaults apply to ordinary and sub edge
labels; base edge labels retain their existing base-label creation contract.
Existing explicit styles retain their color and display settings.
Style keys use `display_fields` and `join_symbols`, not camel-case keys.
`PRIMARY_KEY` labels still require existing properties and matching
`primary_keys`; defaults do not relax schema validation.

## GraphSpace permissions and query execution

With authentication enabled, `DEFAULT` follows the Server authentication setting. Hubble's **Browse only** preset (`GS_READ_ONLY`, `observer`) grants `READ` for REST access to graph data and schema. It does not grant `EXECUTE`. A Gremlin request can return HTTP 403 even for a read-only traversal. The preset also excludes Cypher execution.

For users who need to run Gremlin or Cypher, **Read, write and execute** (`GS_READ_WRITE`, `analyst`) grants `READ`, `WRITE`, `DELETE` and `EXECUTE`. To keep existing data permissions, use the Auth API to grant `EXECUTE` explicitly on the required resource. Script execution is a separate privilege.

**1.8.x TODO** — Design a restricted read-only query channel that validates a parsed abstract syntax tree (AST) against an allowlist, rejects arbitrary Groovy/Java and all mutations, and enforces existing read scopes. This is future work. The observer preset remains unchanged.

## Long Gremlin queries

The integration endpoint `POST {prefix}/gremlin` accepts `query`, `username`
and `password`, and requires the authenticated session. The workspace endpoint
`gremlin-query` has its own request model. Use HTTPS when sending credentials
outside a trusted local network.

A transport timeout returns HTTP 504 with a concise timeout message. Detailed
exceptions remain available as the server-side cause. For long queries, submit
`POST /graphspaces/{space}/graphs/{graph}/jobs/gremlin` directly to Server with
`{"gremlin":"g.V().hasLabel(\"person\").count()"}`. Poll the returned task ID at
`GET /graphspaces/{space}/graphs/{graph}/tasks/{task_id}` until terminal status,
then read `task_result`. Hubble transport and Server evaluation timeouts are
independent; a failed synchronous response is not an exact graph count.

Servers without GraphSpace (including 1.5 standalone) use
`POST /graphs/{graph}/jobs/gremlin` and `GET /graphs/{graph}/tasks/{task_id}` instead.
Cypher transport timeouts also return HTTP 504 with a Cypher-specific message.
Check Server connectivity for connection timeouts before retrying a long query as a task.

## Cluster-wide SaaS metrics

`GET /api/v1.3/saas/metrics` combines graph-space statistics with
cluster-wide Prometheus request counts. It requires a PD-backed deployment
and an authenticated Server super administrator. A graph-space administrator
cannot read this cluster-wide response.

A missing login returns HTTP 401 when authentication is enabled. A caller
without the Server's super-administrator permission, including anonymous
mode, receives HTTP 403. Hubble checks authorization on every request,
including when the aggregate is already cached.

These routes also require a PD-backed deployment and an authenticated Server
super administrator because they execute or manage expressions for the shared Prometheus.

- `GET /api/v1.3/saas/graphspaces/{graphspace}/graphs/{graph}/request-distribution` executes the supplied query.
- `GET /api/v1.3/saas/graphspaces/{graphspace}/graphs/{graph}/request-details` executes stored application queries.
- `POST /api/v1.3/graphspaces/{graphspace}/graphs/{graph}/applications` stores the application's query expressions.
- `DELETE /api/v1.3/graphspaces/{graphspace}/graphs/{graph}/applications/{appName}/{appType}` removes an application's
  stored queries.

Those routes use the same HTTP 401 and 403 behavior as the cluster aggregate
when the request reaches the SaaS permission check. Hubble checks graph-space
access first. In anonymous mode, a private or missing graph space returns
HTTP 404 before the SaaS permission check.
Typed schema and element metrics remain available through the graph and
graph-space metrics APIs under their existing graph-space permissions.
