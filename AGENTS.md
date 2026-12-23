# AGENTS.md

`quota-hub`（`WhyByDefault/quota-hub`）是将多个免费额度 AI 供应商接入 CLIProxyAPI（CPA）的原生动态库插件（纯 Go 标准库，零第三方依赖），源自上游 [`cxy2730/CLIProxyAPI-freetier2api-plugin`](https://github.com/cxy2730/CLIProxyAPI-freetier2api-plugin)。

## 运行时与当前代码标识符

- 工具链：Go `1.26.10`、`CGO_ENABLED=1`、无 `go.sum`（禁止引入第三方运行时依赖）。CPA v8.1.27 官方镜像实际以 Go `1.26.12` 构建，插件固定用同系列 Debian glibc 镜像 `golang:1.26.10` 构建，通过 C ABI 通信，补丁号差异不影响加载。
- 代码标识符尚未随项目改名，修改文档或代码时严格保持现状：
  - 插件 ID / Provider Key：`freetier`（`internal/core/vendor.go`、`internal/app/main.go`）
  - 状态目录环境变量：`FREETIER2API_PLUGIN_HOME`（默认依次回退至 `~/.cli-proxy-api/freetier`（若存在 `~/.cli-proxy-api`）、`~/.freetier-plugin`，用户主目录不可用时回退至 `os.TempDir()/.freetier-plugin`，见 `internal/admin/config.go`）
  - 默认宿主端口与控制台路径：`http://<host>:8317/v0/resource/plugins/freetier/console`
  - `internal/app/app.go` 的 `DefaultVersion` 当前仍为 `"0.1.49"`；正式版本号由构建期 `-ldflags "-X main.pluginVersion=<tag>"` 注入（`main.go`）。

## 必跑 CI 门禁

对照 `.github/workflows/ci.yml`，改动 Go 代码后提交前必须全部通过（本机无 Go 1.26.10 时，`vet`/`test`/`build` 等 `go` 子命令可用 `./scripts/godocker.sh <subcmd>`；该脚本仅包装 `go`，不能用于 `gofmt`，无本机 `gofmt` 时直接用 `golang:1.26.10` 容器执行 `gofmt`）：

```bash
test -z "$(gofmt -l . | grep -v '^cpasdk/')"
go vet ./...
go test ./... -count=1 -timeout 300s
go test -race ./internal/core ./internal/state ./internal/auth ./internal/tasks ./internal/admin -count=1
go test -tags live ./tests/live -run '^$' -count=1
go build -buildmode=c-shared -o /dev/null .
```

## 构建与平台约束

- 容器构建固定使用 Debian glibc 镜像 `golang:1.26.10`（见 `scripts/godocker.sh`、`scripts/build.sh`）；禁止使用 Alpine musl（宿主 CPA 为 Debian glibc，musl 产出的 `.so` 会因缺少 `libc.musl-*.so` 而 `dlopen` 失败）。`Dockerfile` 只复制编译必需输入（`go.mod`、`main.go`、`cgo.go`、`cpasdk/`、`internal/`），禁止 `COPY . .` 把整个仓库上下文送入 builder。
- Linux CI 构建矩阵固定钉在 `ubuntu-24.04`：`ubuntu-latest`（26.04）的 gcc 会为 `runtime/cgo` 编译出 AVX 指令，导致产物在无 AVX 的旧 x86-64 CPU 上加载即 `SIGILL`（`CC`/`CGO_CFLAGS` 无法覆盖）。

## 架构强守卫

权威规则见 `tests/architecture_test.go`，以下约束均由单测强制拦截：

- **内部包白名单与分层边界**：`internal/` 一级目录必须在 `internalPackages` 登记；除组合根 `app` 与供应商容器 `vendors`（由各 `vendors/<name>` 条目在 `layerRules` 逐一声明并经 `TestEveryVendorHasLayerRule` 反向校验）外，其余内部包须与 `layerRules` 双向同步。
- **供应商单包封闭白名单**（`internal/vendors/<name>`，目录名须以小写字母开头、仅含小写字母/数字，package 名与目录名一致，禁止子包与符号链接）：
  - 6 个必备文件：`adapter.go`、`chat.go`、`credential.go`、`models.go`、`errors.go`、`login.go`（所有登录渠道合并在唯一的 `login.go`，禁止 `login_*.go`）。
  - 3 个可选文件：`tasks.go`、`clientid.go`、`trials.go`。
  - 测试放同目录 `*_test.go`；静态资源放 `assets/` 且与 `//go:embed` 双向匹配。
- **供应商依赖与注册**：
  - 供应商包的生产代码内部 `import` 白名单严格限定为 `catalog`、`core`、`hostbridge`、`logger`；禁止跨供应商 import；标准库与 `cpasdk` 仍可用；`tests/integration` 与 `tests/live` 允许按需直接导入内部包做集成测试。
  - `internal/app/vendors.go` 是全库唯一允许 import 具体供应商并在 `BuiltinFactories` 注册的组合根。
  - 供应商禁止直接调用宿主凭证写回接口（源码不得出现 `MethodHostAuthSave`、`MethodAuthSave`、`host.auth.save`）；续期刷新只实现 `core.Refresher`，由 `internal/tasks` + `internal/app` 统一编排写回，而登录、手动导入与启停等凭证保存由 `internal/admin` 处理。
- **底层与测试布局**：
  - `internal/core` 只允许依赖 `cpasdk` 与标准库。
  - 根包 C ABI 单测与源码同目录（`cgo_test.go`、`cgo_hostbuffer_test.go`）；`tests/` 根目录只保留 `architecture_test.go`，集成测试放 `tests/integration/`。

## C ABI 只读红线与 `cpasdk/` 同步

- **宿主请求缓冲区只读借用**（`cgo.go` 的 `hostRequestBytes` / `isReadOnlyRequestMethod`，详见 `cpasdk/README.md`）：当前仅 `response.normalize_before` 直接借用宿主内存。新增方法进入该名单前，必须同时满足：**只读**（不修改入参）、**不持有**（不保存切片片段）、**不异步**（不在调用返回后或 goroutine 中访问）。
- **`cpasdk/` 同步保留项**：`cpasdk/` 是 CLIProxyAPI v8.1.27（Schema 13，ABI 1）的 vendored 副本，`gofmt` 刻意排除该目录。从宿主同步 `pluginabi/types.go` 与 `pluginapi/types.go` 时，必须保留以下 3 处本地扩展：
  1. `pluginapi.QuotaFetchResponse.Claim` 与 `pluginapi.ClaimStatus`
  2. `pluginapi.ManagementRequest.Context` / `RequestContext()`
  3. 标准库 `encoding/json`（替代上游 `github.com/MoeForge/moego/json`）

## 安全、脱敏与操作红线

- 禁止提交真实凭证、Token、Cookie、抓包或个人账号信息；日志与报错仅输出脱敏摘要。
- 禁止触碰本地 `8788` 端口或实例。
- 默认不执行 `*_live_test.go` 或带 `-tags live` 的实测（门禁只做编译校验），避免产生真实上游流量或触发账号风控。
