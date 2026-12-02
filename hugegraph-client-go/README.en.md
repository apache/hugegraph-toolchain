# hugegraph-client-go

[中文](README.md)

Go client SDK for Apache HugeGraph (WIP).

## Installation

```bash
go get github.com/apache/hugegraph-toolchain/hugegraph-client-go
```

## Package Architecture

- `hugegraph` (`hugegraph.go`): Client configuration (`Config`) and entry points (`NewCommonClient`, `NewDefaultCommonClient`) returning `*CommonClient`.
- `hgtransport` (`hgtransport/`): HTTP transport wrapper (`Client`), authentication (Basic Auth), and pluggable loggers (`TextLogger`, `ColorLogger`, `CurlLogger`, `JSONLogger`).
- `api` (`api/`): Request construction and generic response wrapper (`api.Transport`, `api.Response`).
- `api/v1` (`api/v1/`): Typed v1 REST API packages:
  - `Version`, `Schema` (embedded on `*CommonClient`)
  - `propertykey` (`client.Propertykey`)
  - `vertexlabel` (`client.VertexLabel`)
  - `edgelabel` (`client.EdgeLabel`)
  - `vertex` (`client.Vertex`)
  - `gremlin` (`client.Gremlin`)

## Implemented APIs

| Client Field / Method | Package | Operations |
| --- | --- | --- |
| `client.Version` | `api/v1` | Get HugeGraph server version (`/versions`) |
| `client.Schema` | `api/v1` | Get full graph schema (`/schema`) |
| `client.Propertykey` | `api/v1/propertykey` | `Create`, `GetAll`, `GetByName`, `UpdateUserdata`, `DeleteByName` |
| `client.VertexLabel` | `api/v1/vertexlabel` | `Create`, `GetAll`, `GetByName`, `UpdateUserdata`, `DeleteByName` |
| `client.EdgeLabel` | `api/v1/edgelabel` | `Create`, `GetAll`, `DeleteByName` |
| `client.Vertex` | `api/v1/vertex` | `Create`, `BatchCreate`, `UpdateProperties` (see current limitations below) |
| `client.Gremlin` | `api/v1/gremlin` | `Get`, `Post` |

> **Current WIP limitations**:
> - `Config.Host` currently validates with `net.ParseIP`, so pass an IP address (for example `"127.0.0.1"`) rather than a hostname like `"localhost"`. Transport currently uses `http`.
> - `api/v1/edge` is not implemented yet.
> - `client.Vertex` request/response types currently reference `internal/model.Vertex`, which prevents external Go modules from constructing vertex payloads directly. Use `client.Gremlin.Post` for vertex/edge queries from external modules until public model types are exposed.

## Quick Start

### 1. Initialize the client

```go
package main

import (
	"fmt"
	"log"
	"net/http"
	"os"

	hugegraph "github.com/apache/hugegraph-toolchain/hugegraph-client-go"
	"github.com/apache/hugegraph-toolchain/hugegraph-client-go/hgtransport"
)

func main() {
	client, err := hugegraph.NewCommonClient(hugegraph.Config{
		Host:       "127.0.0.1",
		Port:       8080,
		GraphSpace: "", // Set e.g. "DEFAULT" for HugeGraph 1.7+ graphspace routes
		Graph:      "hugegraph",
		Username:   "admin",
		Password:   "pa",
		Logger: &hgtransport.ColorLogger{
			Output:             os.Stdout,
			EnableRequestBody:  true,
			EnableResponseBody: true,
		},
	})
	if err != nil {
		log.Fatalf("Error creating the client: %v", err)
	}

	res, err := client.Version()
	if err != nil {
		log.Fatalf("Error getting version: %v", err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		log.Fatalf("Unexpected HTTP status: %d", res.StatusCode)
	}

	fmt.Printf("HugeGraph version: %s (core=%s, api=%s, gremlin=%s)\n",
		res.Versions.Version,
		res.Versions.Core,
		res.Versions.API,
		res.Versions.Gremlin,
	)
}
```

### 2. Query schema and run Gremlin

```go
schemaResp, err := client.Schema()
if err != nil {
	log.Fatalf("Error getting schema: %v", err)
}
defer schemaResp.Body.Close()

if schemaResp.StatusCode != http.StatusOK {
	log.Fatalf("Unexpected HTTP status: %d", schemaResp.StatusCode)
}
fmt.Printf("PropertyKeys=%d VertexLabels=%d EdgeLabels=%d\n",
	len(schemaResp.Data.Propertykeys),
	len(schemaResp.Data.Vertexlabels),
	len(schemaResp.Data.Edgelabels),
)

gremlinResp, err := client.Gremlin.Post(
	client.Gremlin.Post.WithGremlin("g.V().limit(5)"),
)
if err != nil {
	log.Fatalf("Error running Gremlin query: %v", err)
}
defer gremlinResp.Body.Close()

if gremlinResp.StatusCode != http.StatusOK {
	log.Fatalf("Gremlin query failed with HTTP %d: %s", gremlinResp.StatusCode, gremlinResp.Data.Message)
}
fmt.Printf("Result: %+v\n", gremlinResp.Data.Result.Data)
```

### 3. Define schema (PropertyKey, VertexLabel, EdgeLabel)

```go
import (
	"log"
	"net/http"

	"github.com/apache/hugegraph-toolchain/hugegraph-client-go/api/v1/edgelabel"
	"github.com/apache/hugegraph-toolchain/hugegraph-client-go/api/v1/propertykey"
	"github.com/apache/hugegraph-toolchain/hugegraph-client-go/api/v1/vertexlabel"
)

pkResp, err := client.Propertykey.Create(
	client.Propertykey.Create.WithReqData(propertykey.CreateRequestData{
		Name:        "name",
		DataType:    "TEXT",
		Cardinality: "SINGLE",
	}),
)
if err != nil {
	log.Fatalf("Error creating property key: %v", err)
}
defer pkResp.Body.Close()
if pkResp.StatusCode != http.StatusAccepted && pkResp.StatusCode != http.StatusCreated && pkResp.StatusCode != http.StatusOK {
	log.Fatalf("Create property key failed with HTTP %d", pkResp.StatusCode)
}

vlResp, err := client.VertexLabel.Create(
	client.VertexLabel.Create.WithReqData(vertexlabel.CreateRequestData{
		Name:             "person",
		IDStrategy:       "PRIMARY_KEY",
		Properties:       []string{"name"},
		PrimaryKeys:      []string{"name"},
		EnableLabelIndex: true,
	}),
)
if err != nil {
	log.Fatalf("Error creating vertex label: %v", err)
}
defer vlResp.Body.Close()
if vlResp.StatusCode != http.StatusCreated && vlResp.StatusCode != http.StatusOK {
	log.Fatalf("Create vertex label failed with HTTP %d", vlResp.StatusCode)
}

elResp, err := client.EdgeLabel.Create(
	client.EdgeLabel.Create.WithReqData(edgelabel.CreateRequestData{
		Name:             "knows",
		SourceLabel:      "person",
		TargetLabel:      "person",
		Frequency:        "SINGLE",
		Properties:       nil, // nil or empty slice creates a propertyless edge label
		EnableLabelIndex: true,
	}),
)
if err != nil {
	log.Fatalf("Error creating edge label: %v", err)
}
defer elResp.Body.Close()
if elResp.StatusCode != http.StatusCreated && elResp.StatusCode != http.StatusOK {
	log.Fatalf("Create edge label failed with HTTP %d", elResp.StatusCode)
}
```

### 4. Check request results

- Edge label `Properties` may be `nil` or an empty slice to create a propertyless edge type.
- Typed APIs return `err` for request validation, transport, response reading, or JSON decoding errors.
- HTTP 4xx/5xx responses with a JSON error body can still return `err == nil`; for example, creating a vertex with a missing label returns HTTP 400.
- Always check `err` first, then inspect `response.StatusCode`; `err == nil` alone does not mean the operation succeeded.

## Runnable Examples

Complete, compiling example programs live under [`examples/`](./examples):

- [`examples/quickstart/main.go`](./examples/quickstart/main.go): Connect to HugeGraph, check server version, fetch schema, and execute a Gremlin query.
- [`examples/schema/main.go`](./examples/schema/main.go): Create and list property keys, vertex labels, and edge labels.

Run an example against a local HugeGraph Server:

```bash
go run ./examples/quickstart
# Optional environment overrides:
# HUGEGRAPH_HOST=127.0.0.1 HUGEGRAPH_PORT=8080 HUGEGRAPH_GRAPH=hugegraph HUGEGRAPH_GRAPHSPACE=DEFAULT go run ./examples/quickstart
```

## Development & Testing

```bash
go fmt ./...
go vet ./...
# Unit tests that do not require a live HugeGraph Server:
go test . ./hgtransport ./api ./examples/...
# Full test suite (requires a running HugeGraph Server on 127.0.0.1:8080):
make test
```
