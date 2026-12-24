# cpasdk

本目录是 CLIProxyAPI 宿主 ABI/JSON 契约的 **vendored 副本**，不是第三方依赖：

- `pluginabi/types.go` 对齐宿主 `sdk/pluginabi/types.go`；
- `pluginapi/types.go` 对齐宿主 `sdk/pluginapi/types.go`。

**当前对齐版本：CLIProxyAPI v8.1.27（`SchemaVersion = 13`，ABI 仍为 1）。**

v8.1.27 把契约升到 13，新增能力包括：

- schema 12：Responses compaction 插件接口，以及 `model.route` 的 `alt` 路由提示
- schema 13：响应拦截器与流式分片拦截器可选择不接收重复的大请求体
- `supports_decisions` 模型元数据和执行器用量测量值（`UsageMeasurement`）

开启成员功能（`members_enabled`）需要 CPA v8.1.27（Schema 13）或兼容版本。
插件声明 `ResponseInterceptorOmitRequestBodies`，成员模型清单拦截只读取身份和目录数据。
契约协商为 `min(宿主版本, 13)`。`UsageMeasurements` 可供后续报告上游真实计费使用。

v8.1.4 起 `Capabilities` 多了一个 `ExecutorAuthProviders []string`（宿主把 Home 选中的
凭证透传给插件 Executor，见宿主 `internal/pluginhost/executor_route.go`）。本插件的凭证
全部由插件自己管理，因此该字段恒为空、不参与 Home 分发——同步时保留字段、不填值。

同步方式：从宿主对应版本复制这两个文件，保持排版一致；`gofmt` 检查刻意排除本目录。
宿主升级 ABI 时先更新这里，再调整 `internal/app` 的 RPC 适配层。

## 同步时必须手工回填的本地扩展

上游没有这两处，直接覆盖会把它们删掉（编译期就会报错，别等到运行）：

1. `pluginapi.QuotaFetchResponse.Claim` + `pluginapi.ClaimStatus`
   控制台的「领取套餐」按钮靠它渲染。
2. `pluginapi.ManagementRequest.Context` / `RequestContext()`
   只给测试注入请求上下文用（`json:"-"`，不上线传输）。

## 与上游的唯一实现差异

上游两个文件都 import `github.com/MoeForge/moego/json`（含 `ojson` 零拷贝解析）。
本仓库不引入第三方依赖，统一改成 `encoding/json`；`parseExcludeCandidatesJSON`
用 `encoding/json` 等价重写（该函数只服务 `SchedulerContinuity`，本插件未实现）。

## 契约版本协商

插件声明的 `schema_version` 不能写死成最新版本：宿主侧校验是
「插件版本 > 宿主版本就拒绝加载」，而 CPA 8.0.0 是 6、8.1.0 是 10。
`internal/app` 的 `negotiatedSchemaVersion` 会按宿主在 `plugin.register` /
`plugin.reconfigure` 里送的 `schema_version` 降级，跨版本分发同一份 `.so` 才不会
在老宿主上直接加载失败。

启用图片路由（`image_aware_routing`）或成员功能时，插件声明
`request_interceptor_omit_body_after`。后置拦截清除图片内部标记，并在开启成员功能时
按宿主 scope、原始成员 Key、模型授权和凭证归属复核访问。Schema 7 起宿主支持该省略声明。
仅开启成员功能时也省略前置拦截请求体，开启图片路由时前置拦截读取请求体识别图片。
成员鉴权读取协议转换前的请求体，拒绝有歧义的模型字段。执行器复核原始和翻译后的
请求体，并将出站模型固定为本次授权所选凭证上的官方模型。

插件未声明 v8 裸 body 补丁、v9 多供应商模型、v10 多 auth 标识、
v11 scheduler 取消通知、v12 compaction、openai-decisions 或流式响应头初始化时的请求体省略。
插件在执行请求前按供应商还原模型别名。新增声明前请核对
`internal/app/schema_negotiation_test.go` 中的能力与方法一致性用例。

## 宿主请求缓冲区契约（`cliproxy_plugin_api.call` 的 `request`）

- 宿主侧约定：`request` / `request_len` 指向的内存在**本次同步调用期间**有效，且不会被并发改写；
  调用返回后插件不得再访问它。这条是宿主侧承诺（宿主源码不在本仓库）。
- 插件侧默认用 `C.GoBytes` 复制一份再处理。
- 例外：`response.normalize_before` 在根目录 `cgo.go` 的 `hostRequestBytes` +
  `isReadOnlyRequestMethod` 里直接借用宿主缓冲区（每个流式分片都会带着两份完整请求体，
  复制开销与请求大小成正比）。
- 因此进入该名单的方法必须满足：**只读**（不修改入参）、**不持有**（不保存任何切片片段）、
  **不异步**（不在调用返回后的 goroutine 里访问）。新增方法前先确认这三条。
