# hugegraph-client-go

[English](README.en.md)

基于 Go 语言的 Apache HugeGraph Client SDK（开发中 / WIP）。

## 安装

```bash
go get github.com/apache/hugegraph-toolchain/hugegraph-client-go
```

## 包结构

- `hugegraph`（`hugegraph.go`）：客户端配置 `Config` 与入口构造函数 `NewCommonClient`、`NewDefaultCommonClient`，返回 `*CommonClient`。
- `hgtransport`（`hgtransport/`）：HTTP 传输封装 `Client`、Basic Auth 认证及可插拔日志器（`TextLogger`、`ColorLogger`、`CurlLogger`、`JSONLogger`）。
- `api`（`api/`）：请求构建与通用响应封装（`api.Transport`、`api.Response`）。
- `api/v1`（`api/v1/`）：v1 REST API 封装：
  - `Version`、`Schema`（内嵌在 `*CommonClient` 中）
  - `propertykey`（`client.Propertykey`）
  - `vertexlabel`（`client.VertexLabel`）
  - `edgelabel`（`client.EdgeLabel`）
  - `vertex`（`client.Vertex`）
  - `gremlin`（`client.Gremlin`）

## 已实现的 API

| 客户端字段 / 方法 | 包路径 | 操作 |
| --- | --- | --- |
| `client.Version` | `api/v1` | 获取 HugeGraph 服务端版本信息（`/versions`） |
| `client.Schema` | `api/v1` | 获取完整图 Schema（`/schema`） |
| `client.Propertykey` | `api/v1/propertykey` | `Create`、`GetAll`、`GetByName`、`UpdateUserdata`、`DeleteByName` |
| `client.VertexLabel` | `api/v1/vertexlabel` | `Create`、`GetAll`、`GetByName`、`UpdateUserdata`、`DeleteByName` |
| `client.EdgeLabel` | `api/v1/edgelabel` | `Create`、`GetAll`、`DeleteByName` |
| `client.Vertex` | `api/v1/vertex` | `Create`、`BatchCreate`、`UpdateProperties` |
| `client.Gremlin` | `api/v1/gremlin` | `Get`、`Post` |

> **当前 WIP 限制**：
> - `Config.Host` 当前使用 `net.ParseIP` 校验，请传入 IP 地址（如 `"127.0.0.1"`），暂不支持 `"localhost"` 等主机名；传输协议当前固定为 `http`。
> - `api/v1/edge` 尚未实现。

导入 `github.com/apache/hugegraph-toolchain/hugegraph-client-go/api/v1/vertex` 后，可向 `WithVertex` 传入 `vertex.Data`，向 `WithVertices` 传入 `[]vertex.Data`。更新属性时，向 `WithAction` 传入 `vertex.ActionAppend` 或 `vertex.ActionEliminate`。

## 快速开始

### 1. 初始化客户端并获取版本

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
		GraphSpace: "", // 使用 HugeGraph 1.7+ 图空间路由时可设为 "DEFAULT"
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

### 2. 查询 Schema 与执行 Gremlin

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

### 3. 定义 Schema（PropertyKey、VertexLabel、EdgeLabel）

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
		Properties:       nil, // nil 或空切片用于创建无属性的边类型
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

### 4. 检查请求结果

- Edge label 的 `Properties` 可以是 `nil` 或空切片，用于创建无属性的边类型。
- 类型化 API 返回的 `err` 表示请求校验、传输、读取或 JSON 解码错误。
- 返回 JSON 错误体的 HTTP 4xx/5xx 仍可能返回 `err == nil`，例如创建顶点时指定不存在的 label 会返回 HTTP 400。
- 请先检查 `err`，再检查 `response.StatusCode`，不能只用 `err == nil` 判断操作成功。

## 可运行示例

完整可编译的示例程序位于 [`examples/`](./examples)：

- [`examples/quickstart/main.go`](./examples/quickstart/main.go)：连接 HugeGraph、获取服务端版本、查询 Schema 并执行 Gremlin 查询。
- [`examples/schema/main.go`](./examples/schema/main.go)：创建并列举 PropertyKey、VertexLabel 与 EdgeLabel。

连接本地 HugeGraph Server 运行示例：

```bash
go run ./examples/quickstart
# 可选环境变量覆盖：
# HUGEGRAPH_HOST=127.0.0.1 HUGEGRAPH_PORT=8080 HUGEGRAPH_GRAPH=hugegraph HUGEGRAPH_GRAPHSPACE=DEFAULT go run ./examples/quickstart
```

## 开发与测试

```bash
go fmt ./...
go vet ./...
# 无需运行 HugeGraph Server 的单元测试：
go test . ./hgtransport ./api ./examples/...
# 完整测试套件（需本地 127.0.0.1:8080 运行 HugeGraph Server）：
make test
```
