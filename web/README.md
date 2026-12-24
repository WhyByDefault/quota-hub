# 成员工作台

在 CPA 中开启 `members_enabled` 并重启。浏览器打开同一部署下的 `/v0/resource/plugins/freetier/connect`，使用管理员发放的成员 Key 登录。操作步骤和模型授权语义见[主文档](../README.md#8-成员首次接入)。管理员继续使用原有的 `/console` 入口和独立管理密钥。

## 构建与验证

使用 Node.js 22.24.0、npm 10。React、ReactDOM、TypeScript、Vite 及类型声明只在构建时安装，全部由锁文件固定。插件随仓库内的静态文件构建，无需 Node.js、CDN 或额外服务。

```sh
cd web
npm ci --prefer-offline --ignore-scripts --no-audit --no-fund
npm run lint
npm test
npm run build
git status --short -- ../internal/admin/memberweb
```

首次缺少缓存时，`npm ci` 从 npm 仓库取得锁文件指定的包。缓存齐全可用 `--offline` 替换 `--prefer-offline`。类型检查、单测和构建都可离线运行。测试使用 Node 内置测试器。开发服务器 `npm run dev` 只提供页面资源，完整验证请重建插件后使用 CPA 同源入口。不要在开发服务器输入真实凭证。

Vite 只清理和重建 `internal/admin/memberweb/`。请把产物和源码一同提交，CI 会重建后检查变更、删除与未跟踪文件。Go 通过 `internal/admin/member_portal.go` 中的 `go:embed` 嵌入这些文件。静态文件名固定，页面脚本、样式和许可证均由 CPA 资源路由提供，响应禁止缓存。

## 成员接口

CPA v8.1.27 的插件资源只支持 GET，且不经过管理鉴权。以下操作都在成员入口后追加路径。每次请求只接受一个 `Authorization: Bearer …`，显式禁用缓存，不接收来自 URL、Cookie 或其他成员 ID 的身份。会话只在浏览器内存中使用，服务端只保留摘要和 15 分钟有效期，同一成员最多保留 8 个会话。

| 路径 | 入参和返回 |
| --- | --- |
| `/login` | 用成员 Key 换取短期 `token` 和 `expires_in`，其余接口只接受会话 |
| `/me` | 返回当前成员显示名、接入地址和服务端筛选的模型 |
| `/export` | 查询参数为 `client`、`model` 和可选 `lang`。返回文件名、操作指引、配置正文和可选的 Cherry Studio 字段 |
| `/verify` | 查询参数为 `client`、`model`。必须携带从 1 开始递增的 `X-Quota-Hub-Verify` 头，返回验证结果和延迟或受控错误码 |
| `/logout` | 销毁当前会话 |

`/me` 和 `/export` 使用 `X-Quota-Hub-Base` 传递浏览器从当前部署推导的公开地址（含反向代理路径前缀和 `/v1`）。反向代理需透传成员鉴权和工作台专用头。地址只用于展示和导出。服务端验证始终由本机 CPA 按当前成员身份向指定的 `freetier` 模型发起一次固定请求。验证会消耗上游资源，同一成员只允许一个在途请求，整个实例最多同时验证四次。20 秒后工作台接口可返回超时，宿主回调仍在执行时保留名额。客户端切换会丢弃旧结果，无法撤回已进入上游的调用。

成员工作台不保存用量和调用历史。配置复制和下载前会重新取当前授权，内容变化时先刷新预览。导出文件只包含本机填入 Key 的指引或环境变量引用。

## 回归

- 在仓库根目录运行 `./tests/e2e/members_http.sh`。脚本使用预先缓存的 CPA v8.1.27 和 Go 1.26.10 镜像，合成凭证和容器回环上游，无外网及本机端口映射。
- 在 1440×960 和 390×844 视口切换中英文，检查模型卡片、长预览折行、复制拒绝回退、下载文件及验证结果。按 Ctrl/⌘ + K 可打开跳转菜单，按 1–7 选择页面，Esc 关闭并回到触发位置。
- 复核未分配、禁用、撤销和轮换，在验证时切换客户端或模型。会话失效应回到登录页，配置和旧结果应清空。
