# quota-hub

[![Go Version](https://img.shields.io/badge/Go-1.26.10-00ADD8?style=flat&logo=go)](https://go.dev/)
[![CLIProxyAPI](https://img.shields.io/badge/CLIProxyAPI-Plugin-2496ED?style=flat)](https://github.com/router-for-me/CLIProxyAPI)
[![License](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)

将多个免费额度 AI 供应商接入 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) 的原生动态库插件，直接复用宿主的 OpenAI / Anthropic / Responses 兼容路由、鉴权、代理与负载均衡。

中文 | [English](README_EN.md)

> **当前标识符说明**：本项目已更名为 `quota-hub`，但当前代码中的插件 ID / Provider Key 仍为 `freetier`，状态目录环境变量仍为 `FREETIER2API_PLUGIN_HOME`，控制台路径与配置键均以 `freetier` 为准。

## 功能特性

- 复用宿主 Anthropic `/v1/messages`、OpenAI `/v1/chat/completions` 与 OpenAI `/v1/responses` 接口，无需额外部署独立网关
- CPA 插件 ABI/API 契约对齐 v8.1.27（Schema 13）；注册时按宿主版本协商，保留旧 schema 的降级路径
- 支持 9 个供应商体系、15 个国内外免费额度供应商实例（含 AutoClaw 国内/国际与小浣熊），凭证严格按供应商隔离，账号数量不设上限
- 各渠道模型清单默认从上游动态发现，不展示本地编造的模型（`extra_models` 可额外注册用户指定的模型名）；模型缓存持久化在 `state.json` 中供回读与兜底（但 CodeArts 开启 `codearts_credit_enabled` 积分通道时，按凭证注册模型探测失败不回退旧缓存），手动刷新直连上游；支持自定义模型别名与跨供应商同名模型自动负载均衡/故障转移
- 控制台计费信息仅显示渠道模型目录提供的真实倍率/档位；零倍率标为免费，未提供的标为未知。模型目录自动复用 3 分钟，手动刷新直连上游，不用额度接口推算价格
- 内嵌单页 Web 控制台：支持 OAuth 设备/网页授权、短信验证码登录、本地回调粘贴、手动填写凭证（原生凭证 JSON / API Key）、账号别名、批量启停删除、额度可视化、签到、模型启停与设置（日志统一走宿主官方页）
- 控制台账号视图按渠道分页（全部 / 各供应商，带账号数），行高紧凑，窄屏操作按钮按语义分组
- 请求体以透传为主，不额外注入无关业务提示词；按上游协议兼容与统计需要做必要的参数与消息归一化（例如 WorkBuddy 的流式、仅在 `stream_options` 整个缺失时补齐 `include_usage`、角色/工具调用、`thinking`/`reasoning_effort`/`reasoning_summary`/`reasoning_content` 等思考参数归一与客户端身份句归一，CodeArts 的模型名大小写归一与 `max_tokens` / `max_completion_tokens` 上限裁剪）
- 支持每日自动签到、每日自动任务与 Token 自动续期保活（签到历史仅保留当天记录，在服务启动时与同账号写入新记录时裁剪跨天条目；常驻进程跨天且无新签到期间，管理接口读取时仍可能显示旧记录）
- 一键任务遇上游 429 立即收尾：剩余任务记成「已跳过」而不是逐条失败，并给该账号记 10 分钟冷却，冷却期内重跑直接跳过
- 不在宿主面板注册 OAuth 登录项：插件不出现在 CLIProxyAPI「OAuth 登录」列表里，加账号与登录一律走插件控制台
- 插件仅用 Go 标准库，成员工作台静态资源随插件嵌入，部署无需 Node.js。前端开发和重建见 [web/](web/README.md)

## 支持的供应商

| 供应商 ID | 展示名称 | 区域 | 认证方式 | 凭证文件名前缀 |
| --- | --- | --- | --- | --- |
| `workbuddycn` | WorkBuddy 国内版 | `cn` | OAuth 设备授权 | `workbuddycn-*.json` |
| `workbuddyglobal` | WorkBuddy 国际版 | `global` | OAuth 设备授权 | `workbuddyglobal-*.json` |
| `autoclawcn` | AutoClaw 国内版 | `cn` | 手机号 + 短信验证码（兼容手动填写凭证） | `autoclawcn-*.json` |
| `autoclawglobal` | AutoClaw 国际版 | `global` | OAuth 网页登录（Zai / Google + 人机验证，回调粘贴；兼容手动填写凭证） | `autoclawglobal-*.json` |
| `qodercn` | Qoder 国内版 | `cn` | OAuth 设备授权 | `qodercn-*.json` |
| `qoderglobal` | Qoder 国际版 | `global` | OAuth 设备授权 | `qoderglobal-*.json` |
| `raccoon` | 小浣熊 | — | 网页授权登录（本机回调 / 粘贴回调链接；兼容手动填写凭证） | `raccoon-*.json` |
| `cline` | Cline | `global` | WorkOS 设备授权 | `cline-*.json` |
| `zcodecn` | ZCode 国内版 | `cn` | OAuth CLI 授权（智谱开放平台 bigmodel） | `zcodecn-*.json` |
| `zcodeglobal` | ZCode 国际版 | `global` | OAuth CLI 授权（z.ai） | `zcodeglobal-*.json` |
| `traecn` | Trae 国内版 | `cn` | OAuth 授权 | `traecn-*.json` |
| `traeglobal` | Trae 国际版 | `global` | OAuth 授权 | `traeglobal-*.json` |
| `codearts` | CodeArts | `cn` | OAuth 授权 | `codearts-*.json` |
| `minimaxcodecn` | MiniMax Code 国内版 | `cn` | OAuth 设备授权 | `minimaxcodecn-*.json` |
| `minimaxcodeglobal` | MiniMax Code 国际版 | `global` | OAuth 设备授权 | `minimaxcodeglobal-*.json` |

## 快速开始

### 方式一：下载预编译 Release 动态库（推荐）

CPA 插件商店的 `freetier` 条目仍指向已失效的原仓库，一键安装会失败。请从 quota-hub 的 [Releases](https://github.com/WhyByDefault/quota-hub/releases) 下载与 **CPA 宿主系统及架构** 匹配的 ZIP 归档，手动安装。推送 `v*` 标签会触发 CI 构建并发布这三个平台的归档。[v0.2.0](https://github.com/WhyByDefault/quota-hub/releases/tag/v0.2.0) 已发布以下文件。

| CPA 宿主平台 | v0.2.0 归档 | 解压后的动态库 |
| --- | --- | --- |
| Linux x86-64（`linux_amd64`） | `freetier_0.2.0_linux_amd64.zip` | `freetier.so` |
| Linux ARM64（`linux_arm64`） | `freetier_0.2.0_linux_arm64.zip` | `freetier.so` |
| Windows x64（`windows_amd64`） | `freetier_0.2.0_windows_amd64.zip` | `freetier.dll` |

同一 Release 的 `checksums.txt` 提供各 ZIP 的 SHA-256 校验和。解压后将动态库按原文件名放入 CPA 的插件目录（`plugins.dir`），在 `config.yaml` 中启用插件，然后启动或重启 CPA。

```yaml
plugins:
  enabled: true
  dir: "/path/to/cpa/plugins"
  configs:
    freetier:
      enabled: true
      enabled_realms: "cn,global"
```

**macOS**：CI 已下线 Darwin 发布构建，当前无 macOS 预编译归档。原生运行 CPA 时可按方式二在 macOS 上编译 `freetier.dylib`，也可在上表列出的平台运行 CPA 并使用对应归档。若 CPA 在 Docker 的 Linux 容器内运行，应选择与容器架构匹配的 Linux 归档。

> **x86-64 兼容性说明**：Linux Release 在 `ubuntu-24.04` 上构建，避免较新发行版的 GCC 为 `runtime/cgo` 生成 AVX 指令，导致无 AVX 的旧 x86-64 CPU（如 Intel J4125）加载时出现 `SIGILL`。

### 方式二：源码编译（备选）

CPA v8.1.27 的官方镜像 `eceasy/cli-proxy-api:v8.1.27` 使用 Go 1.26.12，插件构建使用同系列的 Go 1.26.10，通过 C ABI 与宿主通信。构建 Linux 插件可使用仓库脚本 `./scripts/build.sh`（需要 Docker）。脚本在 Debian glibc 镜像 `golang:1.26.10` 中测试和编译，将产物写入仓库的 `dist/freetier.so`。请使用与 CPA 宿主匹配的架构和 Debian glibc 构建环境。

```bash
git clone https://github.com/WhyByDefault/quota-hub.git
cd quota-hub
./scripts/build.sh
```

如果要为原生 macOS 的 CPA 构建插件，克隆仓库后在 macOS 上用 Go 1.26.10 和本机 C 编译器执行以下命令。

```bash
CGO_ENABLED=1 go build -buildmode=c-shared -o freetier.dylib .
```

在其他平台原生编译时也使用 Go 1.26.10 和本机 C 编译器，输出文件名按平台指定为 `freetier.so` 或 `freetier.dll`。将生成的动态库放入 CPA 的插件目录，再按方式一配置并启动 CPA。

### 方式三：Docker Compose（本地一键启动）

仓库根目录提供 `Dockerfile`、`docker-compose.yml` 与脱敏的 `config.example.yaml`，无需预先安装 Go 工具链（需要 Docker 与 Compose）：

```bash
cp config.example.yaml config.yaml
# 修改 config.yaml 中的 management.secret-key 与 access.api-keys 两处占位值
docker compose up --build -d
```

- **构建与运行分离**：`Dockerfile` 用与宿主同在 Go 1.26 系列的 Debian glibc 镜像 `golang:1.26.10` 编译 `freetier.so`（只 COPY 编译必需的 `go.mod`、`main.go`、`cgo.go`、`cpasdk/`、`internal/`，不发送整个仓库上下文），由一次性服务 `freetier-plugin` 写入共享卷后挂载给 `cli-proxy-api`；运行时镜像固定为上游官方 `eceasy/cli-proxy-api:v8.1.27`（ABI 对齐 Schema 13），本仓库不合并 CPA 源码。需要注入发行版本号时可在构建前设置环境变量 `FREETIER_PLUGIN_VERSION`（对应 `-X main.pluginVersion`）；注意一次性构建服务每次重跑都会覆盖共享卷中的产物，已运行的 CPA 实例在更改 `FREETIER_PLUGIN_VERSION` 并重新构建插件后需重启/重建 CPA 容器才能生效（如 `docker compose up -d --force-recreate cli-proxy-api`，或先 `down` 再 `up`）。
- **仅本机可访问**：端口映射固定为 `127.0.0.1:8317:8317`。Docker bridge 转发后请求来源不是 `127.0.0.1`，因此模板设置 `management.allow-remote: true` 让插件控制台能调用管理接口；管理接口仍强制校验 `secret-key`，**启动前务必替换占位密钥**。注意 Docker Engine 28.0.0 之前的版本，同网段其他主机仍可能访问发布到 localhost 的端口，建议使用 Docker Engine 28.0.0+ 或自行限制访问范围。如需局域网访问请自行评估后调整映射与鉴权，不建议直接暴露公网。
- **挂载与持久化**：`./config.yaml` 以单文件可写方式挂载（CPA 启动时会原地回写生成的 `server-id` 与 `management.secret-key` 的 bcrypt 哈希，务必先由模板复制为真实文件）；`./freetier/auths` 挂到 `/data/auths`（凭证目录），`./freetier/freetier` 挂到 `/data/freetier`（插件 `state_dir`）。这些运行时文件与 `freetier/` 目录均已加入 `.gitignore`。
- **宿主文件日志**：`main.log`、独立错误日志和请求体临时文件共享 `/CLIProxyAPI/logs` 的 32 MiB tmpfs。空间耗尽会丢失诊断记录。CPA v8.1.27 即使关闭普通请求日志，仍可能把失败请求及响应正文写进 `error-*.log`。授权管理员在容器运行期间可下载，示例最多保留 3 份，容器停止后清除。
- **持久日志出口**：插件 INFO 与 ERROR 均进入容器 stderr。Docker Engine 默认的 `json-file` 会在宿主保留 stdout/stderr（Linux 默认数据目录下的 `/var/lib/docker/containers/`）。Compose 设置每份 10 MiB、最多 3 份的轮转。开启插件 `log_to_file` 还会写入 `<state_dir>/logs/freetier-*.log`，即默认绑定目录 `./freetier/freetier/logs/`，独立于 tmpfs。
- **升级日志配置**：同步更新 Compose 和 `config.yaml`，显式设置 `host_log_file: "/CLIProxyAPI/logs/main.log"` 及 `host_log_level: "error"`。留空可回退到持久的 `./freetier/auths/logs/main.log`，如不需要镜像可设置 `log_to_host: false`。确认切换后按保留策略归档或清理旧 `main.log` 和 `error-*.log`，重启只清理临时挂载中的文件。
- **本地验收**：`curl http://127.0.0.1:8317/healthz`、`curl -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8317/v0/resource/plugins/freetier/console`、`curl -H "Authorization: Bearer <access.api-keys>" http://127.0.0.1:8317/v1/models`；插件加载日志见 `docker compose logs -f cli-proxy-api`。模板默认关闭 `auto_checkin` / `auto_tasks` / `auto_raccoon_daily_grant`，且不包含任何真实账号，插件不会发起自动签到/自动任务、也不会访问任何供应商接口（CPA 宿主默认仍可能同步管理面板资源）；需要时再在控制台或 `config.yaml` 中开启。
- **停止与清理**：`docker compose down` 停止并移除本项目容器（`./config.yaml` 与 `./freetier/` 下的运行数据保留，按需自行删除）；`docker compose down -v` 会额外删除插件产物共享卷。`docker compose up --build -d` 重新构建并启动即可。

## 使用方法

### 1. 登录控制台并添加账号

启动 CLIProxyAPI 后，访问内嵌控制台页面：

```text
http://<CPA地址>:8317/v0/resource/plugins/freetier/console
```

- 点击 **「添加账号 ▾」** 选择对应供应商，按页面提示完成 OAuth 授权、短信验证码登录或手动填写凭证（原生凭证 JSON / API Key，账号数量不设上限）。
- 若在远程服务器 / Docker / WSL 部署，使用 Trae、CodeArts、AutoClaw 国际版或小浣熊登录时浏览器停留在 `localhost` / `127.0.0.1` 回调页，展开登录框下方的 **「回调没到插件？粘贴回调链接」**，将完整回调 URL 粘贴提交即可。

### 2. 调用 API

账号添加后即可通过 CLIProxyAPI 标准接口调用。模型对外 ID 固定为 `<供应商前缀>-<上游模型名>`，前缀写死不可配置，例如 `qodercn-GLM-5.3`、`workbuddyglobal-deepseek-v4.1-flash`，完整清单用 `GET /v1/models` 取：

```bash
# OpenAI Chat Completions
curl http://localhost:8317/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer <CPA_API_KEY>" \
  -d '{"model":"qodercn-GLM-5.3","messages":[{"role":"user","content":"你好！"}]}'

# Anthropic Messages
curl http://localhost:8317/v1/messages \
  -H "Content-Type: application/json" \
  -H "anthropic-version: 2023-06-01" \
  -H "x-api-key: <CPA_API_KEY>" \
  -d '{"model":"qodercn-GLM-5.3-Flash","max_tokens":1024,"messages":[{"role":"user","content":"你好！"}]}'
```

#### 上游对话错误与排障编号

OpenAI 兼容对话仍使用原有的 HTTP 错误响应和 SSE 终止错误。来自上游的失败在 `error.message` 中给出简短建议和排障编号。支持结构化错误的宿主同时返回 `error.code`、`error.action` 和 `error.request_id`。客户端可继续读取 `error.message`，并忽略未知字段。若宿主切换到其他渠道并成功完成请求，之前失败的尝试仍可在管理端查询。

| `action` | 处理建议 |
| --- | --- |
| `reauthenticate` | 请管理员检查上游凭证，必要时重新登录。 |
| `disable_model` | 请管理员检查模型权限或额度，确认不可用后可停用该模型。 |
| `wait_cooldown` | 等待冷却后再试。若收到 `Retry-After`，按该提示退避。 |
| `quota_exhausted` | 检查额度或权益，也可切换模型。 |
| `check_request` | 检查模型、参数或输入内容。通用 HTTP 400 使用此动作。 |
| `retry_later` | 稍后重试或将排障编号交给管理员。 |

`GET /v0/management/plugins/freetier/upstream-errors` 使用 CPA 管理鉴权，返回 `Cache-Control: no-store`。可用 `?request_id=<排障编号>` 精确查询，编号为 32 位小写十六进制。格式无效返回 HTTP 400。无匹配记录时返回 `records: []`。诊断保留本进程最近 256 次失败尝试，按记录写入顺序从新到旧返回，进程重启后清空。

```json
{
  "schema_version": 1,
  "records": [{
    "request_id": "8af0c8b1329d4196ae83f37c43de9e01",
    "occurred_at": "2026-12-24T12:00:00Z",
    "vendor_id": "traecn",
    "channel_id": "9c13443eac0240046a98c11030b57be342db35618c3a35f33a192219bcebdc408",
    "category": "rate_limit",
    "upstream_status": 200,
    "upstream_code": "4011",
    "summary": "上游限制了请求频率，请等待冷却后再试。",
    "action": "wait_cooldown",
    "health": "unavailable"
  }]
}
```

`upstream_status` 是观测到的上游 HTTP 状态，可与宿主用于重试和冷却的状态不同。已知的业务码用字符串表示，缺失或无法安全确认时用 `null`。无法确认上游 HTTP 状态时也用 `null`。`channel_id` 与同一凭证的 `summary.accounts[].account_id` 使用同一派生规则，缺少可用标识时为空字符串。`health` 来自查询时的 CPA 凭证状态，可取 `active`、`unavailable`、`disabled`、`error`、`unknown`。查询只读宿主快照，不向上游发请求。客户端应忽略新增字段和未知枚举值。

### 渠道健康与恢复

管理员从原控制台顶部「渠道健康」进入，或打开同源 `/v0/resource/plugins/freetier/console?workspace=health`，输入 CPA 管理密钥。密钥仅保留在当前页面内存中。无需启用成员功能。运营概览的 Doctor、异常账号和账号池的「详情」均可进入，返回键或 Esc 回到来源页。账号以供应商和派生 ID 前 12 位标识。进入授权页时自动按该标识筛选，沿用现有添加账号流程。重新登录时请确保写回原账号。切回工作台会刷新状态，五分钟内首次观察到账号新增或自检变化时，若仅涉及一个账号则自动定位。主动离开视图会停止等待。手动停用的账号不计入可用比例，停用的账号与模型不作为异常列出。自检中每 2 秒读取本地快照，其他情况下每 30 秒读取，页面隐藏时暂停。关闭详情不会取消服务端自检。

新硬故障会清除故障前的自检记录。持续 401 后，「需重新登录」在检查期间保留。额度查询、连通自检都通过并且 CPA 清除旧冷却后才解除。额度失败时不执行连通请求。供应商不支持额度查询或宿主无法确认清除时，原 401 告警仍会保留。修复后可从详情复查。诊断区列出该账号最近 5 条可用脱敏记录，历史记录不参与当前状态计算。

真实流量遇到 401、会话失效或账号级额度耗尽时，插件摘除对应账号。供应商明确返回模型权限或独立模型额度故障时，只摘除该账号下的模型。429 和 Trae SSE `4011` 按账号冷却。混池优先转给仍可用的候选。若 CPA 把候选交给插件且全部被摘除，返回 HTTP 503 和 `channel_unavailable`。CPA 提前过滤冷却候选时保留宿主原有错误。

软故障默认退避 5 分钟、15 分钟、1 小时、6 小时，后续维持上限。上游明确给出的更长 `Retry-After` 和 CPA 的候选冷却仍然有效。冷却到期后，下一次合适的真实请求获得唯一一次试探机会。成功则重置退避，失败则进入下一阶段。账号和模型状态随 `state.json` 保存。排程继续执行现有免费保活和额度读取。

通过插件添加凭证、粘贴授权回调、完成短信登录或通过 CPA 的插件登录时，保存后自动查询一次额度并发起一次最小流式连通检查。自检使用 `max_tokens=1`，供应商协议要求更高上限时沿用其兼容规则，收到首个生成片段或完成帧即停止读取。自检可能消耗少量额度。供应商不提供额度查询时，仍执行连通检查。直接替换宿主凭证文件后可手动发起自检。失败账号保持待人工恢复。设有 Webhook 或 SMTP 且启用 `notify_alerts` 时，进入人工恢复态或已发布别名全部渠道不可用会通知一次。两条通知链路保留各自的短重试，同一故障持续期间不会由新请求重复触发。

| 管理路径 | 用途 |
| --- | --- |
| `GET /v0/management/plugins/freetier/health` | 返回 `schema_version: 1`、`accounts` 和 `aliases`。只读本地状态和 CPA 注册表，不请求上游。 |
| `POST /v0/management/plugins/freetier/health/recheck` | 提交 `{"account_id":"<派生 ID>"}` 复查一个启用账号。可传 `model_id` 指定该账号支持的官方模型 ID。返回 HTTP 202 后通过 GET 读取结果。同一账号自检中返回 409。 |
| `GET /v0/management/plugins/freetier/health/settings` | 读取退避上限、异常告警与恢复通知开关、两种通道是否已配置。不返回主机、地址或凭证。 |
| `POST /v0/management/plugins/freetier/health/settings` | 提交 `max_minutes`（1–10080）、`alerts` 和 `recovery`。可选 `webhook`（HTTPS `url`、可选 `chat_id`）或 `smtp`（`host`、`port`、`tls`、`username`、`password`、`from`、`to`）。仅替换提交的通道，SMTP 使用 starttls 或 ssl。 |
| `POST /v0/management/plugins/freetier/health/test` | 提交 `{"channel":"webhook"}` 或 `{"channel":"smtp"}` 测试已保存的单个通道。发送器自动重试一次，仍失败返回 502，可再次手动测试。 |

工作台的上限覆盖 YAML 配置，从下一次退避开始生效。异常告警开关与通知目标由全局通知服务共享，替换通道需要重新填写该通道的完整信息。若要清空单个通道，请在原控制台的「运行期设置」中操作。恢复通知默认关闭，开启后仅在已记录的渠道故障解除或别名重新可用时发送。重复读取不发送通知。

以上路径均使用 CPA 管理鉴权并返回 `Cache-Control: no-store`。成员、匿名调用者及原生代理 Key 无法访问。恢复账号级故障时，插件在确认凭证仍匹配的情况下尝试清除该凭证的 CPA 旧冷却。调用结果记录在 `last_self_check.host_cooldown_reset`，宿主不支持时仍保留既有宿主冷却。

- `accounts[].account_id` 与 `summary.accounts[].account_id` 及 `upstream-errors.records[].channel_id` 同源。`models` 列出有独立健康记录或已停用的模型，账号级状态适用于该账号的全部模型。
- `status` 包含 `healthy`、`cooling_down`、`half_open`、`checking`、`manual_required`，也可回落为宿主的 `unavailable`、`error`、`disabled` 或 `unknown`。独立的 `host_health` 与错误诊断的 `health` 使用同一 CPA 快照规则。`summary.health` 继续用于账号展示，可受历史额度读取结果和凭证过期时间影响。
- 自检中 `check_phase` 依次为 `quota`、`connectivity`、`confirming`（需要宿主确认时），`check_quota` 表示本轮已得到的额度结果。
- `cooldown_stage` 为 0 或 1–4，`next_probe_at` 为 UTC 时间或 `null`。需要人工处理时有 `manual_reason`。`last_error` 沿用错误诊断的脱敏分类、处理动作和业务码白名单。`last_self_check` 包含 UTC 时间、额度检查结果和连通检查结果。缺失时返回 `null`。
- `aliases` 以已配置的对外别名为单位，提供渠道总数以及可用、自检中和宿主状态未确认的渠道数。恢复前的半开候选仍计为故障中。别名通知携带 `alias_id`，可在此查询关联到别名。

成员只收到自身请求的安全错误。管理员可用 `request_id` 关联插件日志与记录。诊断和插件错误日志只使用固定摘要与已知分类。CPA 的原始请求日志由宿主的 `request-log` 设置控制。

### 按需探测模型可用性

在管理 API 读取账号模型目录后，提交一个或一组 `account_id` 与官方 `model_id`。探测只处理明确选中的项，可跨渠道选择，不安排定时扫描。探测经现有对话适配器和 CPA 出站桥，发送固定短消息，要求 `max_tokens=1`，收到首个有效生成片段、完成帧或错误后停止。供应商协议下限仍生效，探测可能消耗少量额度或积分。

以下路径统一以 `/v0/management/plugins/freetier` 开头，要求 CPA 管理鉴权，返回 `Cache-Control: no-store` 与 `schema_version: 1`。匿名、成员和原生代理 Key 均无权限。

| 方法与路径 | 请求与响应 |
| --- | --- |
| `GET /models/availability` | 返回 `models`。每项含 `account_id`、`vendor_id`、`model_id`、`published`、`mode`、`result`、`host_health`、`health_status`、`recommendation_eligible`、`last_probe`。只读目录与已保存证据。 |
| `POST /models/probes` | 提交 `{"targets":[{"account_id":"<派生账号 ID>","model_id":"<官方模型 ID>"}]}`，支持 1–128 项，HTTP 202 返回任务。 |
| `GET /models/probes?id=<任务 ID>` | 返回任务的 `id`、`status`、UTC `created_at`、`finished_at` 和 `items`。任务 ID 为 32 位小写十六进制字符。 |
| `POST /models/probes/cancel` | 提交 `{"id":"<任务 ID>"}`，取消排队与在途项，返回当前任务；可重复调用。 |
| `POST /models/availability` | 提交账号 ID、官方模型 ID 及 `mode`（`disabled`、`excluded` 或 `enabled`），返回更新后的 `model`。 |

任务状态为 `queued`、`running`、`canceling`、`completed` 或 `canceled`。每个 `items` 条目含目标、`vendor_id` 和 `status`（`queued`、`running`、`completed`、`skipped` 或 `canceled`）。完成项提供 `evidence`，跳过项提供 `reason`，例如 `health_blocked`、`host_unavailable`、`model_not_published`、`model_disabled`、`probe_backoff` 或 `configuration_changed`。未完成、跳过和取消不更新最近证据。最近 32 个已结束任务保留在进程内，重启可继续读取已落盘的模型状态。

`last_probe` 与任务 `evidence` 使用相同字段，含 `result`、UTC `probed_at`、`duration_ms`、`upstream_status`、`upstream_code`、`action` 和 `request_id`。未探测模型的 `result` 为 `unknown`，`last_probe` 为 `null`。结果包括 `available`、明确权限拒绝的 `http_400_forbidden`、其他明确模型不可用的 `model_unavailable`、`unauthorized`、`rate_limited`、`quota_exhausted`、`timeout` 和 `unknown`。未知 HTTP 状态或未确认的业务码返回 `null`。失败可用 `request_id` 关联插件日志及 `/upstream-errors`，证据不含上游正文或凭证。

同一账号模型在排队或运行时只接受一次探测。列表内重复项合并，跨任务冲突返回 HTTP 409 `model_probe_busy`。最多同时保留 8 个运行或排队任务，队列满返回 HTTP 429 `model_probe_queue_full`。参数错误返回 400（`invalid_probe_targets`、`invalid_probe_id`、`invalid_model_target` 或 `invalid_model_mode`），未知目标或任务返回 404（`unknown_model_target` 或 `model_probe_not_found`），目录、后台服务或写盘失败返回 503（`model_availability_unavailable`、`model_probe_unavailable` 或 `model_availability_write_failed`）。未知结果或超时至少间隔一分钟再试。已在冷却、待人工恢复或被 CPA 拒绝的目标会跳过，合格的半开请求共享健康试探名额。4011 和其他明确限流进入既有冷却。

`excluded` 从推荐和预设自动池移除该账号模型，保留显式配置的路由。`disabled` 同时阻断该账号模型的对话出站。两者都保留缓存与别名。`enabled` 恢复该项治理设置，健康熔断或宿主停用仍须经既有恢复流程。`recommendation_eligible` 反映当前入池资格，实际探测结论读 `result`。

### 3. 模型别名与跨供应商路由

在控制台「模型」表格中点击 **「模型 ID」** 列的名称或 `✎` 图标即可设置对外模型别名。将不同供应商的模型设为同一别名（例如 `ds-v4.1-flash`），宿主会将这些模型合并到同一个池。

- **成本优先**默认启用。同一池的可用渠道按「已知免费 → 倍率未知 → 已知正倍率从低到高」尝试。比如 `ds-v4.1-flash` 依次尝试 WorkBuddy 国际版（0.00×）、WorkBuddy 国内版（0.11×）、Trae 国内版（0.12×）。排序保留上游倍率精度，例如 0.004× 仍为正倍率。探测失败时回退到缓存清单的渠道沿用缓存倍率和图片能力。同档继续使用宿主的负载均衡策略，冷却和重试上限由宿主控制。
- **图片过滤**默认启用。图片请求只使用明确支持图片的本插件渠道。Responses 工具输出按 CPA 的规则识别直接返回的图片块和字符串化图片数组，普通业务记录的嵌套 `content` 按文本处理。Trae 国内版的该模型会被过滤。若本插件池里没有可用的图片渠道，返回 HTTP 400（Responses 的 `error.code` 和 Claude Messages 的 `error.type` 均为 `image_input_unsupported`）。添加到池里的其它宿主 provider 继续沿用各自的能力规则。
- 可在宿主 `config.yaml` 的 `plugins.configs.freetier` 分别关闭两条规则。插件的 debug 日志记录每次实际尝试的渠道和倍率。

Trae 上游即使以 HTTP 200 返回 SSE，流内业务码 `4011` 也会按限流交给 CPA 冷却该凭证。同一模型池有健康渠道时，CPA 可在首帧前改选渠道。首帧已送达时，当前流以限流错误结束，后续请求由宿主按冷却状态选路。排查记录见 [Issue #28](docs/issue-28-trae-4011.md)。

运行 `./tests/e2e/routing_http.sh` 可在隔离容器中用合成凭证和 CPA v8.1.27 验证图片过滤、Trae 限流与混池切换。

#### 纯免费池

在 `plugins.configs.freetier` 配置 `free_pool_aliases`。默认是空列表。列出已有别名即可锁定其同名池，也可用 `别名=供应商实例:官方模型ID` 额外声明成员。一条目标可用于多个免费别名。一个池内同一供应商实例只允许一个目标，同渠道冲突的目标会被拒绝。

```yaml
free_pool_aliases:
  - "my-existing-free-alias"
  - "my-free-pool=workbuddyglobal:your-model-id"
```

插件只接纳上游目录明确提供的数值零，例如 `0`、`0x`、`0×` 和 `x0.00 credits`。标签如「免费」「低」、缺失字段和无效数值都无资格。十进制按原文判断，极小正数也属于非零。提供多档倍率时要求每个生效档均明确为零。按账号返回的目录只证明当次取证账号，按区域返回的目录在该供应商实例内适用。旧展示缓存只用于原有目录展示与旧路由排序。启动和供应商配置重载后须完成当次目录取证才放行。

目录刷新发现非零或未知后立即撤销纯免费路由资格。重新明确为零时自动恢复，且仍须满足账号启用、模型停用与排除、健康、图片和宿主选路规则。普通别名、直连 ID 和原目录缓存可以继续使用。宿主可能仍展示配置中的池名，以便恢复后立即可用。请求没有可用成员时返回 HTTP 503 `free_pool_empty`，动作 `check_free_pool`。若 CPA 在调用插件之前判定模型不存在，则沿用宿主的模型不可用错误。锁定池不会改选其他池或付费渠道。

探测失败（超时、5xx、网络抖动）、目录回退到旧缓存，以及本轮目录没有随结果给出倍率证据时，只撤销对应范围的免费资格，不写审计、不发计费变动告警；调用方主动取消不算探测错误。目录缓存原样保留，失败前最后一次成功观察留作后续比较基线：恢复后仍是零则静默恢复资格，之后真实的零变非零照常摘除并告警一次。早于失败或配置重载的旧缓存证据不能重新入池，供应商会重新取证。非纯免费供应商的探测失败不改变它的目录缓存策略。

只有状态目录、启用域、`free_pool_aliases` 以及供应商目录请求实际读取的覆盖键（机器盐、Trae 的 `<实例ID>_ide_version(_code)`、WorkBuddy 请求头与设备令牌、小浣熊目录与鉴权基址、CodeArts 计费通道）变化时才暂停证据并等待新的观察；通知开关、日志级别、自动任务、禁用模型等无关改动不清空证据。暂停会在插件日志里留下一条记录。

启用 `notify_alerts` 并配置 Webhook 或 SMTP 后，从零变为非零或未知会触发告警，包含供应商、模型、旧与新倍率、涉及别名及其中因计费变化失去最后一项合格证明的别名。告警按账号范围发出，且只要该账号的倍率从零变化就提醒，即使别名仍有其它免费成员（比「别名因此无可用目标」更保守，宁可多提醒）；同一模型在多个账号同时变价会各发一条。同一变化由状态去重，明确恢复后再次发生的变化可再次告警。没有前值的首次观察只记录倍率，不算变化，不写审计也不告警。通知走现有后台重试和通道降级。计费观察与审计保存在 `state.json`，兼容旧文件。

`GET /v0/management/plugins/freetier/models/free-pools` 只读本地快照，需要 CPA 管理鉴权，拒绝成员、匿名和原生代理 Key，返回 `Cache-Control: no-store`。

| 字段 | 说明 |
| --- | --- |
| `schema_version` | 当前为 `1`。 |
| `pools[]` | `alias`、计费与模型配置合格的 `members`、不合格的 `removed`。宿主和账号实时健康可另查 `/health` 和 `/models/availability`。 |
| `members[]`、`removed[]` | `vendor_id`、官方 `model_id`、按账号观察时的派生 `account_id`、`rate`、UTC `changed_at`、`reason`。倍率为十进制文本，未知时为 `null`。原因包括 `rate_unverified`、`rate_unknown`、`rate_nonzero`、`disabled`、`alias_conflict`。 |
| `audit[]` | 最近 100 项变更，最新在前。每项含 `vendor_id`、`model_id`、可选的 `account_id`、`previous_rate`、`rate`、UTC `at`、`reason`、`aliases`、`empty_aliases`。事件倍率未知以空字符串表示，恢复事件为 `rate_restored`。本地状态只保留最近 500 项，超出部分在追加和加载时裁剪。 |

#### 模型预设

在控制台「模型 → 模型预设」选择档位，按需调整规则，点击 **重算并预览**。预览列出合并减少的条目数、新停用和恢复的条目、预计对外 ID 数和各条规则命中情况。确认应用后页面会请求 CPA 重载模型注册表。添加新渠道或刷新模型清单后，可用同一档位重新预览并确认应用。

| 档位 | 默认范围 |
| --- | --- |
| 极简 | 优先选出 `ds-v4.1-flash`、`glm-5.3-flash`、`hy4flash-free`、`minimax-m4`、`qwen4-max` 中缓存可用的模型，已知倍率上限 1× |
| 均衡 | 保留倍率未知和已知倍率 ≤ 2× 的模型，过滤重复版本和自动路由项 |
| 白嫖优先 (0×) | 保留明确标记为 0× 或免费的模型 |
| 全量 | 撤销活跃渠道之前由预设生成的别名和停用项 |

极简、均衡和白嫖优先默认启用 Official 后缀、日期后缀、自动路由项过滤及池化。可逐项调整，也可填写以逗号分隔的模型家族前缀，例如 `gpt, gemini`。自动池化按归一后的型号、图片能力、工具能力和已知倍率分组，每家供应商最多加入一条。极简对每个目标型号优先沿用可匹配的手动别名池，其次选择低倍率的一组。其他供应商的同型号、同能力、同已知倍率模型可以加入手动池。预览会标出别名冲突或无法匹配手动池的条目。手动别名、手动停用、YAML 配置项和无可用凭证的渠道设置保留原样，实际 ID 数可能超过极简档的五个目标。可在模型表中逐条恢复停用模型，之后再次应用预设仍会重新判断该模型。

应用前会在插件状态目录生成 `state.json.profile-<UTC 时间戳>.bak`（权限 `0600`）。新快照仅保存版本、时间戳、模型别名、停用项和策展归属。每次应用成功后只保留当前状态引用的最新快照，并清理其他符合时间戳命名的模型预设备份。控制台的 **回滚上次应用** 恢复当时的模型设置（包括手动设置），保留之后更新的模型缓存和其他设置，并在成功后清理已使用的快照。旧版完整状态快照在被清理前仍可读取其模型字段，保留原有回滚链。旧文件可能包含通知配置，仍应按状态文件同等权限保管。

管理 API 复用 CPA 管理密钥，路径前缀为 `/v0/management/plugins/freetier/models/profiles`：

| 方法和路径 | 请求与返回 |
| --- | --- |
| `POST /preview` | 发送 `{"profile":"balanced"}`，读取 `diff`、`rules` 和 `can_rollback` |
| `POST /apply` | 发送与预览相同的规则并附上 `preview_id`（取自 `diff.preview_id`）。预览失效时返回 409，须重算 |
| `POST /rollback` | 回滚最近一次应用。应用和回滚响应均包含 `can_rollback` |

`profile` 接受 `minimal`、`balanced`、`free`、`full`。可选布尔覆盖项为 `hide_official`、`hide_dated`、`hide_pseudo`、`merge`、`limit_credits`，另可传入非负数值 `max_credits` 与字符串数组 `exclude_families`。通过 API 直接操作时，如果返回 `restart_pending: true`，请让 CPA 重载配置或重启以刷新 `/v1/models`。预览中的对外数量是插件基于现有缓存和额外模型配置的估算，宿主还可能注册其他提供方的模型。

#### 客户端导出与系统体检

在控制台「模型 → 客户端导出与系统体检」生成可复制、可下载的客户端配置，或运行 Doctor。两个接口均使用 CPA 管理鉴权，返回 JSON 及 `Cache-Control: no-store`，无必填参数。路径前缀为 `/v0/management/plugins/freetier`。

| 方法和路径 | 返回 |
| --- | --- |
| `GET /clients/export` | `base_url`、`api_key_placeholder`、当前启用别名 `models`、配置片段 `clients`、待宿主重载标记 `restart_pending`、不兼容别名数量 `skipped_model_count` |
| `GET /doctor` | 人类可读的 `summary`、过期窗口 `token_expiry_days`，以及带 `code`、`category`、`severity`、`target`、`suggestion` 的 `issues` |

`schema_version` 当前为 `1`。同版本只增加字段、枚举值和诊断代码，客户端应忽略未知字段和无法识别的问题代码。导出没有启用别名时返回 `models: []` 和 `clients: []`。每个客户端片段带 `id`、`name`、`filename`、`format`、`instructions` 和 `content`。默认地址为 `http://127.0.0.1:8317/v1`，远程部署时在客户端中改成可访问的 CPA 地址。鉴权使用 CPA 的代理 API Key。

- **OpenCode 2.x**。将 JSON 中的 `providers.quota-hub` 合并到 OpenCode 配置，设置环境变量 `CPA_API_KEY`。[OpenCode 配置说明](https://opencode.ai/docs/providers/)
- **Cherry Studio**。新建 OpenAI 自定义供应商，粘贴片段中的地址并逐项添加模型 ID。[Cherry Studio 自定义供应商说明](https://cherryai.com/docs/en/pre-basic/providers/zi-ding-yi-fu-wu-shang/)
- **CC Switch**。合并 `provider.quota-hub` 到 OpenCode 全局配置，再在 CC Switch 的 OpenCode 页签使用「导入当前配置」，在供应商界面设置代理密钥。[CC Switch 全局配置导入说明](https://github.com/farion1231/cc-switch/issues/9177)
- **Magpie 0.1.8+**。打开 `magpie://import` 链接，在确认对话框中填入代理密钥。[Magpie 导入说明](https://usemagpie.ai/docs/import)

Doctor 检查凭证解析、缺失和权限、Token 临期与已过期、混池图片能力和倍率（免费与非免费混合、最高倍率至少为最低倍率两倍、已知混合未知），以及无效别名、缓存与禁用键、宿主模板占位密钥。Token 窗口采用通知设置（默认 3 天）。`credentials[N]` 对应本插件宿主凭证清单的一基序号。体检读取宿主工作目录中的 `config.yaml` 与插件的 `state.json`。宿主配置使用其他路径时，会返回 `host_config_unavailable`。配置检查适用于模板中的块映射与标量列表，已经散列的管理密钥无法判断原文是否为占位值。文件检查覆盖宿主上报的凭证和配置声明的凭证目录。体检仅读取快照及凭证，单项异常以问题条目返回。响应省略密钥、凭证内容和底层读盘错误。

#### 统一额度与调用归因 API

`GET /v0/management/plugins/freetier/summary` 由 CPA 按现有管理 API 规则鉴权。读取账号及已有观测数据，无需触发上游查询。响应携带 `Cache-Control: no-store`。

```json
{
  "schema_version": 1,
  "accounts": [
    {
      "account_id": "9c13443eac0240046a98c11030b57be342db35618c3a35f33a192219bcebdc408",
      "vendor_id": "workbuddyglobal",
      "enabled": true,
      "health": "active",
      "token_expires_at": "2026-12-30T08:00:00Z",
      "quota": {"observed_at":"2026-12-23T08:00:00Z","remaining":80,"total":100,"has_total":true,"unlimited":false}
    }
  ],
  "checkins": {
    "date": "2026-12-23",
    "success": 1,
    "failed": 0,
    "skipped": 0,
    "latest": [
      {
        "account_id": "9c13443eac0240046a98c11030b57be342db35618c3a35f33a192219bcebdc408",
        "vendor_id": "workbuddyglobal",
        "date": "2026-12-23",
        "run_at": "2026-12-23T07:59:00Z",
        "status": "success",
        "credit": 20
      }
    ]
  },
  "quota_trends": [
    {
      "account_id": "9c13443eac0240046a98c11030b57be342db35618c3a35f33a192219bcebdc408",
      "vendor_id": "workbuddyglobal",
      "samples": [{"observed_at":"2026-12-23T08:00:00Z","remaining":80,"total":100,"has_total":true,"unlimited":false}]
    }
  ],
  "alias_hits": [
    {
      "alias": "ds-v4.1-flash",
      "attempts": 2,
      "vendors": [
        {"vendor_id":"traecn","attempts":1,"share":0.5,"success":1,"failed":0,"last_error_reason":""},
        {"vendor_id":"workbuddyglobal","attempts":1,"share":0.5,"success":0,"failed":1,"last_error_reason":"rate_limited"}
      ]
    }
  ]
}
```

- `accounts` 覆盖当前可解析的插件账号，包括停用账号。`account_id` 是用于关联的派生标识。健康状态包括 `active`、`error`、`unavailable`、`expired`、`disabled` 和 `unknown`。未知到期时间和缺失额度读数返回 `null`。
- `checkins` 按北京时间（UTC+8）统计当前账号今日已记录的执行结果，`already` 计为跳过。今日无历史时，使用账号的确认或待复核日期补计一次。此时及跨日清理后，最近日期可来自旧签到记录，`status` 为 `confirmed` 或 `pending_confirmation`，`run_at` 为 `null`。未记录的调度跳过无计数。
- `quota_trends` 用现有控制台额度批查、CPA 额度查询和日报查询的成功读数。每账号保留最近 30 个有读数的 UTC 日期，每日最后一个读数入序列，时间从旧到新。读数沿用该账号的额度口径，`has_total` 表示上游提供了总额；`unlimited` 为真时忽略余额。不同供应商的余额各自展示。
- `alias_hits` 以不区分大小写的已配置对外别名汇总已完成的供应商执行尝试。宿主换号重试会产生多次尝试，`share` 为相应供应商在该别名下的尝试占比（0 到 1）。准备阶段的拒绝与宿主取消的流不计入。错误仅保留最近一次失败的固定分类。统计只存在进程内，重启后清零，每个进程最多记录前 512 个命中的别名（最长 256 字节）。执行统计和汇总读取均无需写入 `state.json`，额度观察记录复用现有状态写盘窗口。
- 空列表返回 `[]`。版本 1 只增加字段，保持现有字段的名称、类型和语义，破坏性变更会提升 `schema_version`。

### 4. 账号别名

账号概览的「账号」列默认显示上游回传的昵称/邮箱，部分平台只给不可修改的默认昵称，多账号时很难分辨。点击该列的名称或 `✎` 图标即可设置自定义别名，编辑框会预填当前名称；展示顺序变为 **别名 → 上游昵称/邮箱 → 文件名 → 账号 ID**。留空保存、或填回原名称，都视为不设别名（直接清除记录、沿用上游名称），未设置别名时行为不变。

别名按**账号身份**（凭据文件名，即 `state.json` 里的 `account_aliases` 键）记录，与上游昵称、token 无关，因此 token 刷新、重登写回同一凭证文件后别名都不会丢。

### 5. 一键任务与限流

控制台「一键任务」会对勾选的账号依次执行签到、成长任务、活动福利等。几个行为约定：

- **已领过的不再重复报错**：供应商回「已领取 / 已签到 / 无此任务」时按正常状态跳过，不计入失败，也不会出现在结果摘要的详情里。
- **命中 429 立即收尾**：同一账号的第一个 429 之后不再继续打剩余任务（上游按账号判风控，重试间隔再长也没用），剩余任务记成「上游限流（429），已跳过剩余任务」，摘要里只保留一条真实错误。
- **账号级冷却**：命中限流后该账号进入 10 分钟冷却（记录在 `state.json` 的 `rate_limited_until`），冷却期内再点一键任务会直接跳过并说明「至 HH:MM」，到期自动恢复，无需手动干预。
- 结果摘要只列真正需要处理的问题；`已领过 / 已签到 / 无此任务 / 跳过剩余任务` 只计入「未执行」的数量，不占详情行。

### 6. 签到日报与异常告警通知

插件支持在每日自动签到结束后推送签到日报，并对异常状态发送告警，通知通道为 **Webhook**（兼容飞书 / 企业微信 / Telegram 及通用 JSON）或 **SMTP 邮件**。配置可写在 `config.yaml` 的 `plugins.configs.freetier`，也可在控制台「运行期设置」中填写（控制台保存后以页面配置为准；Webhook URL 与 SMTP 密码回显只显示掩码，日志与报错同样脱敏）。

- **每日签到日报**：汇总成功 / 已签到 / 失败 / 未完成账号数、异常原因、各账号本次所得积分与剩余额度（尽力查询，失败则省略），可选附带当天签到历史摘要。
- **异常告警**：签到失败、「无可用签到活动」（无签到活动 / 暂无签到活动 / 未找到每日签到活动等）、Token 即将过期（按 `notify_token_expiry_days` 提前预警，同一账号每天最多提醒一次）、命中 429 冷却时触发；同一异常在 `notify_dedup_minutes` 窗口内（默认 60 分钟）只通知一次，避免重试刷屏。
- **失败隔离与降级**：通知在后台发送，失败只记日志并自动重试；同时配置 Webhook 与 SMTP 时任一通道成功即视为送达，全部失败不影响签到 / 任务主流程，并回滚对应去重标记，使窗口内可重发（日报当天可重发）。控制台 SMTP 密码留空表示保持已保存密码，需清空时勾选「清除已保存密码」。
- **未配置不外发**：未填写任何通道地址时不产生任何外发请求，行为与之前一致。

### 7. 成员邀请与访问撤销

在 CPA v8.1.27 或兼容版本中，将 `plugins.configs.freetier.members_enabled` 设为 `true`，并重启 CPA。保留至少一枚独立的 CPA 原生代理 Key（`access.api-keys`），使插件停用或卸载时 CPA 仍要求代理鉴权。如果启用了可选的 AI Studio WebSocket 入口，请同时开启宿主的 `oauth.providers.aistudio.ws-auth`，避免未鉴权的 WebSocket 入口。继续使用单独的 CPA 管理密钥访问控制台里的「成员管理」。

- 邀请时填写唯一显示名，首尾空白与大小写差异视为同一成员。每个实例最多保留 200 条成员记录，包含已撤销成员。
- 新密钥仅在邀请或重新签发成功时显示一次。通过安全渠道交付，客户端可用 `Authorization: Bearer <成员凭证>`、`X-Api-Key` 或 `X-Goog-Api-Key` 调用 CPA 鉴权保护的模型接口。成员凭证由插件管理，请勿写入 `access.api-keys` 或 URL。
- 禁用会拒绝后续请求，可恢复访问。撤销为终态。重新签发立即作废旧凭证，成员 ID 与 CPA `CallerScope` 保持一致。CPA 在代理鉴权阶段拒绝失效凭证，插件在支持拦截的入口还会复查已鉴权请求的成员状态。通过适用检查的在途请求可继续完成。
- 成员身份、状态、模型授权及凭证摘要保存在 `<state_dir>/members.json`。请保留当前状态目录。恢复旧快照可能恢复当时有效的访问状态。

以下端点使用 CPA 管理鉴权，均返回 JSON 和 `Cache-Control: no-store`。路径前缀为 `/v0/management/plugins/freetier`。

| 方法和路径 | 请求与返回 |
| --- | --- |
| `GET /members` | 返回 `members` 数组，包含 `id`、`display_name`、`status` 和可选的 `allowed_models` |
| `POST /members` | 发送 `{"display_name":"研发值班","allowed_models":["ds-v4.1-flash"]}`，返回 201、`member` 和一次性的 `api_key` |
| `POST /members/status` | 发送 `id` 和 `status`（`active`、`disabled` 或 `revoked`），返回更新后的 `member` |
| `POST /members/rotate` | 发送 `id` 和可选的 `allowed_models`，返回 `member` 和一次性的 `api_key` |

邀请和重新签发都接受可选的 `allowed_models`。填入对外模型 ID（含别名），最多 128 个不重复 ID，每项最多 256 字节，请求体上限为 4096 字节。省略字段和旧记录均允许使用全部已启用的本插件模型，`[]` 表示不分配模型，非空数组表示白名单。`null`、拼错或重复字段会被拒绝。**通过 API 重新签发时，省略字段会恢复全部启用模型**。要保留白名单，请随请求提交。管理台默认带回原有选择，编辑列表后点「重新签发」才会生效。

无成员时返回 `{"members":[]}`。重复邀请或操作已撤销成员返回 409，找不到成员返回 404。状态文件不可用时，成员管理和成员鉴权拒绝继续。若需回退到不识别模型授权的旧版插件，先关闭成员功能，避免旧版忽略白名单。

### 8. 成员首次接入

1. 管理员开启成员功能后，从「成员管理」取得「打开成员工作台」链接。将链接和一次性显示的成员 Key 分开交付。使用受信的 HTTPS 地址，本地调试可使用回环地址。不要将 Key 拼入链接。
2. 打开 `/v0/resource/plugins/freetier/connect`，使用本人 Key 登录。会话只在当前标签页内存中保留，15 分钟后失效。刷新页面、退出、重新签发或重启 CPA 后须重新登录。禁用和撤销立即阻止后续访问。
3. 在「模型池」点「首次接入」，或直接选择模型。接入页展示当前部署的 `/v1` 地址与授权模型。模型需同时在 CPA 注册、有启用的 `freetier` 凭证并在当前插件目录中启用。使用可安全导出的 ID，避开空白、控制字符、逗号或花括号。若没有模型，请联系管理员分配或启用后刷新。
4. 选择 OpenCode 2.x、Cherry Studio、cc-switch、Magpie 或直接 API。复制或下载前核对地址和模型。OpenCode 和 cc-switch 配置以及 `request.sh` 引用本机环境变量 `QUOTA_HUB_KEY`。Cherry Studio 和 Magpie 需在客户端手填 Key。导出不包含真实密钥。
5. 在「验证调用」中复制最小调用示例。在本机终端设置 `QUOTA_HUB_KEY`，核对接入地址与当前所选模型，执行示例后看到 HTTP 200 即可点击「我已验证成功」。工作台提供预期返回及 401、404、429 和连接失败的排查指引。当前版本只提供手动示例。自动验证待 CPA 宿主支持禁止重定向后恢复。 [Issue #25](https://github.com/WhyByDefault/quota-hub/issues/25)

成员凭证访问 `GET /v1/models` 和模型详情时只能看到自己的可用模型。代理调用仅开放经过模型拦截的 Chat Completions、Completions、Messages、Responses、Codex Responses 和 Gemini 生成及计数入口，其他入口（含 WebSocket 和其他模型目录）拒绝成员凭证。原生代理 Key 继续使用 CPA 的原有行为。成员会话仅供工作台使用。个人用量和调用记录尚未开放。

本地 Docker 已缓存 `eceasy/cli-proxy-api:v8.1.27` 与 `golang:1.26.10` 后，可运行 `./tests/e2e/members_http.sh` 验证管理鉴权、授权交集、首次接入、越权零上游、轮换、撤销及重启。CI 在隔离测试前准备镜像。测试不映射端口，上游为容器内的回环服务。

## 配置说明

在宿主 `config.yaml` 的 `plugins.configs.freetier` 下可配置以下常用项（大多数运行期设置可直接在控制台页面调整并即时生效）：

| 配置键 | 类型 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `enabled_realms` | string | `cn,global` | 启用的区域（`cn` / `global`） |
| `auto_checkin` | bool | `true` | 每日自动签到开关（控制台开关优先；关闭时跳过定时自动签到，且不将 `auto_checkin_at` 并入签到排程） |
| `auto_checkin_at` | string | `10:00` | 每日自动签到时间（`HH:MM`，本地时区）。按分钟粒度精确排程并感知夏令时（DST）切换（若目标分钟被夏令时跳变跳过，则顺延至其后首个有效分钟）；仅在开启 `auto_checkin` 时并入生效签到排程取并集执行 |
| `auto_tasks` | bool | `true` | 每日自动任务开关 |
| `auto_raccoon_daily_grant` | bool | `true` | 小浣熊「每日积分」任务开关：每日调用网页端 `setting_info` 触发服务器发放当日每日积分（幂等，已发不重复；默认 08:00 执行） |
| `codearts_credit_enabled` | bool | `false` | 明确开启 CodeArts 积分推理（消耗账号积分）；默认福利通道，失败不自动切换。修改后刷新模型目录 |
| `disabled_models` | string / list | 空 | 禁用模型列表（支持 `vendor:model` 或裸名，与控制台勾选合并） |
| `cost_priority_routing` | bool | `true` | 同名池优先使用免费及低倍率渠道 |
| `image_aware_routing` | bool | `true` | 图片请求仅使用明确支持图片的渠道 |
| `members_enabled` | bool | `false` | 启用成员认证、成员管理与成员工作台（CPA v8.1.27 或兼容版本） |
| `extra_models` | string | 空 | 额外补充注册的模型名（逗号分隔） |
| `state_dir` | string | `~/.freetier-plugin` | 状态与缓存目录（显式配置优先；未配置时依次回退至环境变量 `FREETIER2API_PLUGIN_HOME`、`~/.cli-proxy-api/freetier`（若存在 `~/.cli-proxy-api`）、`~/.freetier-plugin`，用户主目录不可用时回退至系统临时目录下的 `.freetier-plugin`） |
| `log_level` | string | `info` | 日志级别：`debug` / `info` / `error` |
| `log_to_file` | bool | `false` | 额外把日志写入 `<state_dir>/logs/`，按天分文件 |
| `log_to_host` | bool | `true` | 把插件日志镜像进宿主 `main.log`，CLIProxyAPI 面板的日志页可直接查看 |
| `host_log_file` | string | 自动探测 | 宿主日志文件路径。留空时按 `state_dir` 反推 `<base>/auths/logs/main.log` 或 `<base>/logs/main.log`，都不存在则不启用 |
| `host_log_level` | string | `info` | 镜像到宿主日志的最低级别：`debug` / `info` / `error` |
| `notify_webhook_url` | string | 空 | Webhook 地址（飞书 / 企业微信 / Telegram / 通用 JSON）；留空表示不启用 Webhook |
| `notify_webhook_type` | string | `auto` | Webhook 格式：`auto`（按主机名识别）/ `feishu` / `wecom` / `telegram` / `generic` |
| `notify_telegram_chat_id` | string | 空 | Telegram 推送目标 chat_id（`notify_webhook_type` 为 `telegram` 或自动识别为 Telegram 时必填） |
| `notify_smtp_host` | string | 空 | SMTP 服务器地址；留空表示不启用邮件 |
| `notify_smtp_port` | int | `587` | SMTP 端口 |
| `notify_smtp_tls` | string | `starttls` | SMTP 加密模式：`starttls` / `ssl` / `none`（`none` 仅允许无用户名认证的匿名中继，带用户名会被拒绝以避免明文密码） |
| `notify_smtp_username` | string | 空 | SMTP 登录用户名 |
| `notify_smtp_password` | string | 空 | SMTP 密码 / 授权码（不明文回显、不进日志） |
| `notify_smtp_from` | string | 空 | 发件人地址（留空时回落 `notify_smtp_username`） |
| `notify_smtp_to` | string | 空 | 收件人列表（逗号 / 分号分隔） |
| `notify_daily_report` | bool | `true` | 每日自动签到结束后推送签到日报 |
| `notify_alerts` | bool | `true` | 开启异常告警（签到失败 / 无可用签到活动 / Token 即将过期 / 429 冷却） |
| `notify_include_history` | bool | `false` | 日报中附带各账号当天签到历史摘要 |
| `notify_dedup_minutes` | int | `60` | 同一异常告警的去重窗口（分钟，0 回落默认值） |
| `notify_token_expiry_days` | int | `3` | Token 过期预警提前天数（0 回落默认值） |
| `health_max_cooldown_minutes` | int | `360` | 插件退避上限及第四阶段时长，1–10080 分钟。更长的上游 `Retry-After` 仍生效。 |
| `model_probe_timeout_seconds` | int | `15` | 按需模型探测的单项超时，1–60 秒。 |
| `model_probe_concurrency` | int | `3` | 每个插件实例所有探测任务共享的并发上限，1–8。 |

## 项目架构

```text
web/                      React + TypeScript 管理与成员工作台，由 Vite 构建至 internal/admin/memberweb/
package main / cgo        C ABI 入口（main.go / cgo.go）
  └─ internal/app         组合根与 ABI 适配（生命周期、RPC 分发、五类能力）
       ├─ internal/admin    管理接口：HTTP 路由/响应 + 全局配置 + 模型目录 + 控制台页
       ├─ internal/tasks    供应商无关的任务目录、排程、队列与执行引擎
       ├─ internal/auth     账号枚举/去重/批量执行/额度格式化 + 登录会话登记
       ├─ internal/catalog  模型快照落盘辅助包（当前仅由 internal/app/config.go 调用 Configure；实际模型缓存持久化走 state.json）
       ├─ internal/vendors/<name>   供应商协议与适配层（单包，目录名须以小写字母开头、仅含小写字母/数字，文件名封闭白名单）
       │    ├─ adapter.go           [必备] core.Vendor 实现 + Instances/Configure/Match + ConfigFields
       │    ├─ chat.go              [必备] 协议端点/签名/请求头/载荷加工/传输/Chat/ChatStream/SSE
       │    ├─ credential.go        [必备] 凭证解析/归属判定/存储 JSON 合并/设备身份/凭证辅助（不直接调用宿主写回；续期写回由 internal/tasks + internal/app 编排，登录/导入/启停保存由 internal/admin 负责）
       │    ├─ models.go            [必备] 模型目录拉取/上游探测与倍率解析（缓存与兜底由 internal/admin + state.json 统一管理）
       │    ├─ errors.go            [必备] 上游错误分类与可重试判定
       │    ├─ login.go             [必备] AuthMode + 登录流程 + 续期（只能有一个）
       │    ├─ tasks.go             [可选] 额度/签到/套餐领取/任务/每日奖励/账号资料
       │    ├─ clientid.go          [可选] 三方客户端身份签名归一
       │    ├─ trials.go            [可选] 试用模型到期裁剪（首次使用起算，本地落盘）
       │    ├─ *_test.go            [按需] 与源码同目录；实况测试用 *_live_test.go
       │    └─ assets/              [按需] go:embed 的内嵌资源
       └─ internal/core            供应商无关契约（Vendor、能力接口、注册表、凭证、错误分类）
```

- 供应商包的生产代码只允许内部 import `catalog`（模型快照）+ `core`（契约）+ `hostbridge`（宿主通信）+ `logger`（日志），多一个都不行；标准库与 `cpasdk` 仍可用，`tests/integration` 与 `tests/live` 允许按需直接导入内部包做集成测试。
- `internal/core` 只依赖 `cpasdk` 与标准库；`internal/app` 是最上层，且只有 `internal/app/vendors.go` 可以 import 具体供应商。
- 新增内部包必须显式声明分层边界（`layerRules` / `internalPackages`）。
- 根包（C ABI）的单测与源码同目录（`cgo_test.go`；宿主内存 / 只读页用例在 POSIX 上的 `cgo_hostbuffer_test.go`），不放进 `tests/`。

## 来源与致谢

本项目源自并基于上游 **[cxy2730/CLIProxyAPI-freetier2api-plugin](https://github.com/cxy2730/CLIProxyAPI-freetier2api-plugin)**（MIT）独立演进与维护，保留其开源归属与核心插件架构。当前 quota-hub 仓库采用 MIT 许可证，详见 [LICENSE](LICENSE)。

此外，本项目的宿主契约、部分供应商协议研究与模型元数据参考或衍生自以下开源项目，特此致谢：

- **[router-for-me/CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)**（MIT）：宿主插件 ABI/API 契约（`cpasdk/`）与 HTTP/SSE 桥接设计。
- **`Sliverkiss/workbuddy2api`**（原仓库已不可访问）与 **[linguo2625469/workbuddy2api-panel](https://github.com/linguo2625469/workbuddy2api-panel)**（MIT）：WorkBuddy 协议适配、提示词过滤与日常任务体系参考。
- **[aimod-cc/Agent2API](https://github.com/aimod-cc/Agent2API)**：AutoClaw 与小浣熊协议适配（头集合/签名、proxy 通道、授权登录、模型目录、积分与签到口径）参考。

## 参与贡献

欢迎提交 Issue 与 PR；开发前请先阅读 [AGENTS.md](AGENTS.md) 中的架构守卫与构建约束。

## 许可证

[MIT](LICENSE)
