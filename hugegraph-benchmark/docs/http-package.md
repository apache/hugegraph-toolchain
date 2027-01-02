# HTTP CLI 分发与依赖锁

控制器位于 `components/controller-go`。首次构建前可在联网环境运行以下命令，缓存并核对 `go.mod` 和 `go.sum` 中锁定的 Brotli 解码依赖。独立 HTTP 执行器和全量扫描器各用自己的 Go 模块与工具链锁。

```sh
(cd components/controller-go && go mod download && go mod verify)
npm ci
GOPROXY=off GOTOOLCHAIN=local npm run build
```

`npm run build` 将根目录 `package-lock.json` 的原字节同步到固定资产
`release/dependency-lock.json`，并在 `package.json` 记录字节数与 SHA-256。
`npm run release:check` 和 `npm pack` 的 prepack 检查要求二者逐字节相同，
同时核对包名、版本、入口和依赖声明。更新依赖后先构建，再检查和打包。
此资产保留 npm lock 的声明语义，不改变 npm 的安装行为。

分发包携带 `src/`、`dist/` 和 `release/`。HTTP comparison 的 planner、
report 以及 workflow 库存统一绑定固定发布资产及其校验源码；运行时只读取
当前工具包内的资产。缺失、摘要不符或依赖声明不符会拒绝，消费者目录的
`package-lock.json` 不参与替代。已冻结的旧工具源及证据继续使用原有解释。
源和锁的绑定不证明安装后的第三方包完整性，也不构成性能资格。

## 直接使用预构建包

Linux 和 macOS 上，使用已注册的 Go 执行器时，可以直接解压同一份 tgz，无需安装 npm 依赖。以下示例在当前目录创建 `hgbench` 软链接。请从新目录开始，按机器选择 `linux-x64`、`linux-arm64`、`darwin-x64` 或 `darwin-arm64`。

```sh
tar -xzf hugegraph-hgbench-0.1.0.tgz
ln -s package/dist/native/linux-x64/hgbench hgbench
./hgbench version
./hgbench http throughput run --help
```

保留整个 `package/` 目录。HTTP 执行器仍按[构建和注册流程](http-go-component.md)单独锁定。数据准备、导入、受控环境和观测按具体任务使用 Python、Java 或 Docker。需要 v1 执行器、Node 专项协议或 JavaScript SDK 时使用 npm 安装方式。

## 验证分发包

运行 `node --test tests-normative/http-package.test.mjs` 检查分发包。
其中实际执行 `npm pack`、解包到独立临时目录，物理复制声明的两个生产依赖，
通过解包后的公开 CLI 执行 quick dry-run、plan/verify 和缺失 raw 的失败报告。
在 Linux 或 macOS 设置 `HGBENCH_GO_BINARY` 后，测试还会在安装依赖前直接使用原生控制器。它在本地回环地址发送四次请求，检查答案并验证离线重建的报告。测试无需 Docker 或真实 HugeGraph 服务。

分发文档保留安装、命令、协议和验收范围。本机进度日志、环境交接和运行诊断由
`.gitignore`与`docs/.npmignore`的相同清单排除，原文件仍保留在工作区。
原始证据和旧交付快照不随包分发，相应说明保留为文本，避免分发失效链接。
物理打包检查会核对README和包内文档的全部相对文件链接，并确认关键本机记录未混入，
同时检查全量扫描组件与固定核验向量仍在包内。旧候选归档和远端冻结执行不受此调整影响。
