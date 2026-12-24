# quota-hub

[![Go Version](https://img.shields.io/badge/Go-1.26.10-00ADD8?style=flat&logo=go)](https://go.dev/)
[![CLIProxyAPI](https://img.shields.io/badge/CLIProxyAPI-Plugin-2496ED?style=flat)](https://github.com/router-for-me/CLIProxyAPI)
[![License](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)

A native dynamic library plugin that connects multiple free-tier AI providers to [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI), reusing the host's OpenAI / Anthropic / Responses compatible routing, authentication, proxy, and load balancing.

[中文](README.md) | English

> **Current identifiers**: The project has been renamed to `quota-hub`, but the plugin ID / Provider Key in the current code remains `freetier`, the state directory environment variable remains `FREETIER2API_PLUGIN_HOME`, and console paths and config keys all use `freetier`.

## Features

- Reuses the host's Anthropic `/v1/messages`, OpenAI `/v1/chat/completions`, and OpenAI `/v1/responses` endpoints without running a separate gateway service
- CPA plugin ABI/API contract aligned with v8.1.27 (Schema 13); negotiates by host version at registration and retains the downgrade path for older schemas
- Supports 9 vendor families and 15 free-tier provider instances (including AutoClaw CN/Global and Raccoon), with strict per-vendor credential isolation and no account cap
- Every provider's model catalog is discovered dynamically from upstream by default, and no locally fabricated models are shown (`extra_models` can register additional user-specified model names). The model cache is persisted in `state.json` for read-back and fallback (however, when CodeArts enables the `codearts_credit_enabled` credit channel, per-credential model probing failures do not fall back to a stale cache). Manual refresh contacts upstream directly. Custom model aliases and automatic load balancing / failover for same-name models across providers are supported
- Console billing information shows only the real rates/tiers reported by each provider's model catalog; a zero rate is marked Free and missing data is marked Unknown. Catalogs are reused for 3 minutes, while manual refresh fetches upstream directly; quota endpoints are never used to infer prices
- Built-in single-page Web console: OAuth device/web authorization, SMS verification code login, localhost callback paste, manual credential entry (native credential JSON / API Key), account aliases, batch enable/disable/delete, quota visualization, check-in, model toggling, and settings (logs live in the host's official log page)
- Console account view is paged by provider (All / each vendor, with account counts), rows are compact, and action buttons are grouped by purpose on narrow screens
- Request bodies are mainly passed through without injecting unrelated business prompts; necessary parameter and message normalization is performed for upstream protocol compatibility and statistics (for example WorkBuddy streaming, filling in `include_usage` only when `stream_options` is entirely absent, role/tool-call handling, `thinking`/`reasoning_effort`/`reasoning_summary`/`reasoning_content` thinking-parameter normalization and client identity sentence normalization, and CodeArts model-name case normalization and `max_tokens` / `max_completion_tokens` cap trimming)
- Automated daily check-in, automated daily tasks, and token keepalive refresh (check-in history keeps today's records only; stale entries from previous days are pruned on service startup and whenever a new record is written for the same account, though while a long-running process crosses midnight without new check-ins the management API may still show old records until then)
- Batch tasks stop immediately on an upstream 429: remaining tasks are marked skipped instead of failing one by one, and the account gets a 10-minute cooldown that later runs honor by skipping it
- No OAuth login entry is registered in the host panel: the plugin is absent from CLIProxyAPI's "OAuth login" list, so adding accounts and logging in always go through the plugin console
- Pure Go standard library implementation with zero third-party runtime dependencies

## Supported Providers

| Vendor ID | Display Name | Realm | Auth Mode | Credential File Prefix |
| --- | --- | --- | --- | --- |
| `workbuddycn` | WorkBuddy CN | `cn` | OAuth Device Flow | `workbuddycn-*.json` |
| `workbuddyglobal` | WorkBuddy Global | `global` | OAuth Device Flow | `workbuddyglobal-*.json` |
| `autoclawcn` | AutoClaw CN | `cn` | Phone number + SMS verification code (manual credential entry also supported) | `autoclawcn-*.json` |
| `autoclawglobal` | AutoClaw Global | `global` | OAuth web login (Zai / Google + CAPTCHA, callback paste; manual credential entry also supported) | `autoclawglobal-*.json` |
| `qodercn` | Qoder CN | `cn` | OAuth Device Flow | `qodercn-*.json` |
| `qoderglobal` | Qoder Global | `global` | OAuth Device Flow | `qoderglobal-*.json` |
| `raccoon` | Raccoon (XiaoHuanXiong) | — | Web authorization login (local callback / paste callback link; manual credential entry also supported) | `raccoon-*.json` |
| `cline` | Cline | `global` | WorkOS Device Flow | `cline-*.json` |
| `zcodecn` | ZCode CN | `cn` | OAuth CLI Flow (BigModel) | `zcodecn-*.json` |
| `zcodeglobal` | ZCode Global | `global` | OAuth CLI Flow (z.ai) | `zcodeglobal-*.json` |
| `traecn` | Trae CN | `cn` | OAuth Flow | `traecn-*.json` |
| `traeglobal` | Trae Global | `global` | OAuth Flow | `traeglobal-*.json` |
| `codearts` | CodeArts | `cn` | OAuth Flow | `codearts-*.json` |
| `minimaxcodecn` | MiniMax Code CN | `cn` | OAuth Device Flow | `minimaxcodecn-*.json` |
| `minimaxcodeglobal` | MiniMax Code Global | `global` | OAuth Device Flow | `minimaxcodeglobal-*.json` |

## Quick Start

### Option 1: Download a Prebuilt Release (Recommended)

The `freetier` entry in the CPA plugin store still points to the original repository, which is no longer available. One-click installation will fail. Install manually by downloading the ZIP archive for the **CPA host's operating system and architecture** from the quota-hub [Releases](https://github.com/WhyByDefault/quota-hub/releases) page. Pushing a `v*` tag triggers CI to build and publish archives for these three platforms. [v0.2.0](https://github.com/WhyByDefault/quota-hub/releases/tag/v0.2.0) includes the following files.

| CPA host platform | v0.2.0 archive | Library in the archive |
| --- | --- | --- |
| Linux x86-64 (`linux_amd64`) | `freetier_0.2.0_linux_amd64.zip` | `freetier.so` |
| Linux ARM64 (`linux_arm64`) | `freetier_0.2.0_linux_arm64.zip` | `freetier.so` |
| Windows x64 (`windows_amd64`) | `freetier_0.2.0_windows_amd64.zip` | `freetier.dll` |

The same release includes `checksums.txt` with SHA-256 checksums for the ZIP files. Extract the library to the CPA plugins directory (`plugins.dir`), keeping its original filename. Enable the plugin in `config.yaml`, then start or restart CPA.

```yaml
plugins:
  enabled: true
  dir: "/path/to/cpa/plugins"
  configs:
    freetier:
      enabled: true
      enabled_realms: "cn,global"
```

There are currently no prebuilt **macOS** archives because the Darwin release builds were removed from CI. To run CPA natively on macOS, build `freetier.dylib` as described in Option 2. You can also run CPA on any of the platforms in the table and use its archive. If CPA runs in a Linux container under Docker, choose the Linux archive that matches the container's architecture.

> Linux x86-64 releases are built on `ubuntu-24.04` to avoid newer GCC versions emitting AVX instructions for `runtime/cgo`, which can cause `SIGILL` when loading the library on older x86-64 CPUs without AVX (such as the Intel J4125).

### Option 2: Build from Source (Alternative)

The official CPA v8.1.27 image (`eceasy/cli-proxy-api:v8.1.27`) uses Go 1.26.12. The plugin is built with Go 1.26.10 from the same series and communicates with CPA through the C ABI. To build the Linux plugin, use the repository's `./scripts/build.sh` script (requires Docker). It tests and builds in the Debian glibc image `golang:1.26.10` and writes `dist/freetier.so` in the repository. Use an architecture that matches the CPA host and build with Debian glibc.

```bash
git clone https://github.com/WhyByDefault/quota-hub.git
cd quota-hub
./scripts/build.sh
```

To build the plugin for CPA running natively on macOS, clone the repository and run the following command on macOS with Go 1.26.10 and a native C compiler.

```bash
CGO_ENABLED=1 go build -buildmode=c-shared -o freetier.dylib .
```

For native builds on other platforms, use Go 1.26.10 and a native C compiler, and set the output filename to `freetier.so` or `freetier.dll` as appropriate. Place the resulting library in the CPA plugins directory, then configure and start CPA as described in Option 1.

### Option 3: Docker Compose (Local One-Command Run)

The repository root ships `Dockerfile`, `docker-compose.yml`, and a sanitized `config.example.yaml`; no local Go toolchain is needed (Docker with Compose is required):

```bash
cp config.example.yaml config.yaml
# Replace the two placeholder values in config.yaml: management.secret-key and access.api-keys
docker compose up --build -d
```

- **Build and runtime stay separate**: `Dockerfile` builds `freetier.so` with `golang:1.26.10` from the same Go 1.26 series as the host, using the Debian glibc toolchain (it only COPYs the required build inputs `go.mod`, `main.go`, `cgo.go`, `cpasdk/`, and `internal/`, never the whole repository context); the one-shot `freetier-plugin` service copies the library into a shared volume mounted by `cli-proxy-api`. The runtime image is pinned to the official `eceasy/cli-proxy-api:v8.1.27` (ABI-aligned Schema 13), and no CPA source is merged into this repository. Set the `FREETIER_PLUGIN_VERSION` environment variable before building to inject a release version (`-X main.pluginVersion`). Note that every re-run of the one-shot build service overwrites the artifact in the shared volume, so an already running CPA container must be restarted/recreated after changing `FREETIER_PLUGIN_VERSION` and rebuilding the plugin (for example `docker compose up -d --force-recreate cli-proxy-api`, or `down` then `up`).
- **Loopback only**: the port mapping is fixed to `127.0.0.1:8317:8317`. Because Docker bridge forwarding means requests do not originate from `127.0.0.1`, the template sets `management.allow-remote: true` so the plugin console can call the management API; the management API still enforces the `secret-key`, so **replace the placeholder keys before starting**. Note that on Docker Engine versions before 28.0.0, hosts on the same network may still reach ports published to localhost, so prefer Docker Engine 28.0.0+ or restrict access yourself. Evaluate and adjust the mapping and authentication yourself before exposing it on a LAN; exposing it directly to the public internet is not recommended.
- **Mounts and persistence**: `./config.yaml` is mounted as a writable single file (CPA rewrites the generated `server-id` and the bcrypt hash of `management.secret-key` in place on startup, so copy the template to a real file first); `./freetier/auths` is mounted at `/data/auths` (credential directory) and `./freetier/freetier` at `/data/freetier` (plugin `state_dir`). These runtime files and the `freetier/` directory are all in `.gitignore`.
- **CPA log files**: `main.log`, separate error logs, and temporary request-body files share the 32 MiB tmpfs at `/CLIProxyAPI/logs`. If it fills up, diagnostic writes can fail. With ordinary request logging disabled, CPA v8.1.27 can still capture failed request and response bodies in `error-*.log`. Authorized administrators can download them while the container runs. The example retains up to three error files and clears the temporary mount when the container stops.
- **Persistent logs**: Plugin INFO and ERROR entries both go to container stderr. Docker Engine's default `json-file` driver stores stdout/stderr on the host (under `/var/lib/docker/containers/` with the default Linux data directory). Compose rotates these files at 10 MiB and keeps up to three. Enabling plugin `log_to_file` also writes `<state_dir>/logs/freetier-*.log` to the persistent state mount, which is `./freetier/freetier/logs/` by default.
- **Upgrading log settings**: Update both Compose and `config.yaml`. Set `host_log_file: "/CLIProxyAPI/logs/main.log"` and `host_log_level: "error"` explicitly. Leaving the path blank can fall back to the persistent `./freetier/auths/logs/main.log`. Set `log_to_host: false` to disable mirroring. After verifying the change, archive or remove old `main.log` and `error-*.log` files per your retention policy. Restarting only clears the files on the temporary mount.
- **Local checks**: `curl http://127.0.0.1:8317/healthz`, `curl -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8317/v0/resource/plugins/freetier/console`, and `curl -H "Authorization: Bearer <access.api-keys>" http://127.0.0.1:8317/v1/models`; plugin load logs appear in `docker compose logs -f cli-proxy-api`. The template disables `auto_checkin` / `auto_tasks` / `auto_raccoon_daily_grant` by default and contains no real accounts, so the plugin runs no automatic check-in/tasks and makes no calls to provider APIs (the CPA host itself may still sync management panel resources by default); enable them in the console or `config.yaml` when needed.
- **Stop and clean up**: `docker compose down` stops and removes this project's containers (runtime data under `./config.yaml` and `./freetier/` is preserved; delete it yourself if desired); `docker compose down -v` also removes the shared plugin artifact volume. Re-run `docker compose up --build -d` to rebuild and start again.

## Usage

### 1. Sign In to the Console and Add Accounts

After starting CLIProxyAPI, open the embedded console page:

```text
http://<CPA-HOST>:8317/v0/resource/plugins/freetier/console
```

- In the console, click **"Add account ▾"**, choose the corresponding provider, and follow the on-page prompts to complete OAuth authorization, SMS verification code login, or manual credential entry (native credential JSON / API Key; no account cap).
- When deployed on a remote server / Docker / WSL, logging in with Trae, CodeArts, AutoClaw Global, or Raccoon may leave the browser on a `localhost` / `127.0.0.1` callback page; expand **"Callback didn’t reach the plugin? Paste the callback URL"** below the login box and paste the full callback URL.

### 2. Call the API

Once an account is added, call it through the standard CLIProxyAPI endpoints. External model IDs are fixed as `<vendor-prefix>-<upstream-model-name>`, with the prefix hardcoded and not configurable, for example `qodercn-GLM-5.3` and `workbuddyglobal-deepseek-v4.1-flash`; fetch the full list with `GET /v1/models`:

```bash
# OpenAI Chat Completions
curl http://localhost:8317/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer <CPA_API_KEY>" \
  -d '{"model":"qodercn-GLM-5.3","messages":[{"role":"user","content":"Hello!"}]}'

# Anthropic Messages
curl http://localhost:8317/v1/messages \
  -H "Content-Type: application/json" \
  -H "anthropic-version: 2023-06-01" \
  -H "x-api-key: <CPA_API_KEY>" \
  -d '{"model":"qodercn-GLM-5.3-Flash","max_tokens":1024,"messages":[{"role":"user","content":"Hello!"}]}'
```

#### Upstream chat errors and diagnostics

OpenAI-compatible chat uses the existing HTTP error responses and terminal SSE errors. Upstream failures include a short suggestion and diagnostic ID in `error.message`. Hosts that preserve structured errors also return `error.code`, `error.action`, and `error.request_id`. Clients can continue reading `error.message` and ignore unfamiliar fields. If the host switches channels and succeeds, administrators can still inspect the earlier failed attempt.

| `action` | Suggested response |
| --- | --- |
| `reauthenticate` | Ask an administrator to check the upstream credentials and sign in again if needed. |
| `disable_model` | Check model access and quota. Disable the model if it remains unavailable. |
| `wait_cooldown` | Wait before trying again. Follow `Retry-After` when present. |
| `quota_exhausted` | Check available quota or entitlements, or switch models. |
| `check_request` | Check the model, parameters, or input. Generic upstream HTTP 400 uses this action. |
| `retry_later` | Try again later or share the diagnostic ID with an administrator. |

`GET /v0/management/plugins/freetier/upstream-errors` requires CPA management authentication and returns `Cache-Control: no-store`. Omit the query to list the latest 256 failed attempts in reverse insertion order, or use `?request_id=<id>` to find one. The ID has 32 lowercase hexadecimal characters. An invalid ID returns HTTP 400. Missing or evicted records yield `records: []`. History lives in memory until the process restarts.

The response is `{"schema_version":1,"records":[...]}`. Each record has `request_id`, UTC `occurred_at`, `vendor_id`, `channel_id`, `category`, `upstream_status`, `upstream_code`, `summary`, `action` and `health`. The upstream HTTP status is a number or `null` and can differ from the status CPA uses for cooldown. A recognized business code is a string, such as `"4011"` on an HTTP 200 SSE stream. An absent or unverified code is `null`. The channel ID uses the same derivation as `summary.accounts[].account_id` and can be empty if the credential identifier is unavailable. Health comes from the current CPA credential snapshot and can be `active`, `unavailable`, `disabled`, `error`, or `unknown`. Reading diagnostics makes no upstream requests. Consumers should ignore unfamiliar fields and enum values.

### Channel health and recovery

A 401, an invalid session, or confirmed account-wide quota exhaustion takes that account out of routing. A vendor error that identifies a model entitlement or model-specific quota takes only that account's model out of routing. A 429 or Trae SSE `4011` cools down the affected account. A healthy candidate can take over. When CPA passes candidates to the plugin and none can route, the plugin returns HTTP 503 with `channel_unavailable`. CPA can return its existing cooldown error when it filters all candidates first.

The default backoff is 5 minutes, 15 minutes, 1 hour, then 6 hours per attempt. Longer upstream `Retry-After` values and CPA cooldowns still apply. When the window ends, one eligible live request can test recovery. Success resets the backoff. Failure advances it. Health records persist in `state.json`. Scheduled jobs continue using the existing free keepalive and quota interfaces.

Adding a credential through the plugin, completing callback or SMS login, or completing CPA plugin login triggers a quota read and a minimal streaming check after the credential is saved. The check asks for `max_tokens=1` and stops reading at the first generated chunk or completion frame. Vendor protocol minimums still apply, and the check may use a small amount of quota. Vendors without a quota endpoint still run the connectivity check. After replacing auth files directly, run a manual recheck. When `notify_alerts` is enabled, configured Webhook and SMTP channels receive an alert on entry to manual recovery or when all registered channels for an alias are unavailable. Delivery uses bounded retries, and ongoing traffic does not send the same alert again.

| Management route | Purpose |
| --- | --- |
| `GET /v0/management/plugins/freetier/health` | Returns `schema_version: 1`, `accounts`, and `aliases` from local state and the CPA registry. Makes no upstream requests. |
| `POST /v0/management/plugins/freetier/health/recheck` | Accepts `{"account_id":"<derived ID>"}` for one enabled account, with an optional official `model_id`. Returns HTTP 202 and publishes the result through GET. Returns 409 while that account is being checked. |

Both routes require CPA management authentication and return `Cache-Control: no-store`. Member credentials, anonymous requests, and native proxy keys have no access to these routes. After verifying recovery from an account-wide failure, the plugin tries to clear that credential's CPA cooldown once it confirms the credential still matches. The result is recorded as `last_self_check.host_cooldown_reset`. Hosts without that capability retain their own cooldowns.

- `accounts[].account_id` also appears in the summary and upstream error diagnostics. The `models` array lists models with their own observed health record and disabled models. Account-level health gates all models on that account.
- `status` can be `healthy`, `cooling_down`, `half_open`, `checking`, or `manual_required`. It can also reflect a CPA status of `unavailable`, `error`, `disabled`, or `unknown`. The separate `host_health` field uses the same rules as upstream diagnostics. The existing `summary.health` is an account display status that can also reflect cached quota and token expiry.
- `cooldown_stage` is 0 or 1–4. `next_probe_at` is a UTC timestamp or `null`. An account awaiting action has a `manual_reason`. `last_error` uses the existing safe categories, actions, and business-code allowlist. `last_self_check` has a UTC time, quota outcome, and connectivity outcome. Missing observations are `null`.
- `aliases` counts all registered channels under each configured alias, including available, checking, and unverified channels. A half-open channel remains counted as unavailable until a successful trial. Alias notifications carry the corresponding `alias_id`.

Members receive the safe error from their own request. Administrators can correlate a record with plugin logs via `request_id`. Plugin diagnostics use fixed summaries and known classifications. CPA's raw request logs are controlled separately by the host's `request-log` setting.

### On-demand model availability

Read the account model catalog, then submit one or more explicit pairs of derived `account_id` and official `model_id`. A selection can span channels. Probes run only on demand. The vendor chat adapter sends a short fixed message via the CPA HTTP bridge with `max_tokens=1`, subject to vendor protocol minimums. It stops on the first generated chunk, completion frame, or error. Probing can spend a small amount of quota or credit.

All paths below start with `/v0/management/plugins/freetier`. They require CPA management authentication and return `Cache-Control: no-store` and `schema_version: 1`. Anonymous callers, member credentials, and native proxy keys have no access.

| Method and path | Request and response |
| --- | --- |
| `GET /models/availability` | Returns `models`, each with `account_id`, `vendor_id`, `model_id`, `published`, `mode`, `result`, `host_health`, `health_status`, `recommendation_eligible`, and `last_probe`. Reads local data only. |
| `POST /models/probes` | Send `{"targets":[{"account_id":"<derived ID>","model_id":"<official ID>"}]}` with 1–128 entries. Returns HTTP 202 and a batch. |
| `GET /models/probes?id=<batch ID>` | Returns `id`, `status`, UTC `created_at`, `finished_at`, and `items`. Batch IDs contain 32 lowercase hexadecimal characters. |
| `POST /models/probes/cancel` | Send `{"id":"<batch ID>"}` to cancel queued and in-flight items. Returns the current batch. Repeat calls are safe. |
| `POST /models/availability` | Send the account ID, official model ID, and `mode` of `disabled`, `excluded`, or `enabled`. Returns the updated `model`. |

Batch states are `queued`, `running`, `canceling`, `completed`, and `canceled`. Items carry the target, `vendor_id`, and a `status` of `queued`, `running`, `completed`, `skipped`, or `canceled`. Completed items carry `evidence`. Skipped items carry a `reason`, such as `health_blocked`, `host_unavailable`, `model_not_published`, `model_disabled`, `probe_backoff`, or `configuration_changed`. Only completed probes update the latest evidence. The 32 latest finished tasks live in memory. Model evidence and governance settings persist across restarts in `state.json`.

`last_probe` and `evidence` share `result`, UTC `probed_at`, `duration_ms`, `upstream_status`, `upstream_code`, `action`, and `request_id`. An untested entry has `result: "unknown"` and `last_probe: null`. Results include `available`, `http_400_forbidden` for a confirmed model entitlement failure, `model_unavailable` for other confirmed model failures, `unauthorized`, `rate_limited`, `quota_exhausted`, `timeout`, and `unknown`. Unverified upstream statuses and business codes are `null`. Correlate failures with plugin logs and `/upstream-errors` using `request_id`. Evidence contains no upstream body or credential.

Duplicate targets in one batch coalesce. A target already queued or running causes HTTP 409 `model_probe_busy`. A full queue of eight active batches returns HTTP 429 `model_probe_queue_full`. Invalid input returns 400 (`invalid_probe_targets`, `invalid_probe_id`, `invalid_model_target`, or `invalid_model_mode`). Unknown targets or batches return 404 (`unknown_model_target` or `model_probe_not_found`). Catalog, background service, or persistence failures return 503 (`model_availability_unavailable`, `model_probe_unavailable`, or `model_availability_write_failed`). Unknown results and timeouts have a one-minute retry backoff. Probes honor CPA and plugin health blocks, and half-open probes reserve the same slot as live traffic. Rate limits such as 4011 use existing cooldowns.

`excluded` removes the account model from recommendations and automatic preset pools while preserving manually configured routes. `disabled` also stops chat routing to that account model. Both preserve the catalog cache and aliases. `enabled` restores that model's governance setting. Use the existing health recovery flow for any remaining health or host block. `recommendation_eligible` describes pool selection eligibility. Read `result` for the probe outcome.

### 3. Model Aliases and Cross-Provider Routing

In the Models table of the console, click the name in the **Model ID** column or the `✎` icon to set an external model alias. Assigning the same alias to models from different providers (for example setting the flagship models of several providers to `coding-max`) makes the host merge them automatically and perform load balancing and failover across providers.

When a Trae SSE response carries business code `4011` inside HTTP 200, CPA receives a rate-limit error and cools down the affected credential. CPA can select a healthy channel in the pool before the first chunk. Once a chunk has reached the client, the stream ends with the rate-limit error, and the cooldown applies to subsequent routing. See the [Issue #28 investigation](docs/issue-28-trae-4011.md).

#### Free-only pools

Set `free_pool_aliases` under `plugins.configs.freetier`. The list is empty by default. A name locks an existing alias pool. An entry of the form `alias=vendor-instance:official-model-id` adds a target under that name. You can share a model across several free-only aliases. Each vendor instance can contribute one target per pool. Conflicting targets for the same vendor are rejected.

```yaml
free_pool_aliases:
  - "my-existing-free-alias"
  - "my-free-pool=workbuddyglobal:your-model-id"
```

Admission requires an explicit numeric zero in the upstream catalog, such as `0`, `0x`, `0×`, or `x0.00 credits`. Labels such as “free” and “low”, missing fields, and malformed values are ineligible. The decimal text is checked directly, including tiny positive values. When the catalog exposes multiple active rate tiers, each one must explicitly be zero. Account-scoped evidence applies to the observed account. Region-wide evidence applies to its vendor instance. The display cache still serves existing catalogs and ordinary routing. Startup and vendor configuration reloads require a current catalog observation before admission.

A refresh that observes a nonzero or unknown rate immediately removes that target from free-only routing. A later explicit zero automatically restores eligibility, subject to account enablement, model exclusion and disablement, health, image support, and host selection rules. Ordinary aliases, direct model IDs, and cached catalog entries remain usable according to their existing rules. CPA may still publish configured pool names so they can serve again after recovery. An empty pool returns HTTP 503, `free_pool_empty`, and the action `check_free_pool`. If CPA finds no model before calling the plugin, its usual model-unavailable response applies. Locked pools cannot fall back to paid channels or another pool.

A failed probe (timeout, 5xx, network jitter), a catalog that falls back to an older cache entry, and a catalog call that reports no rate evidence at all only withdraw the affected eligibility. They write no audit event and send no billing-change alert, and a caller cancellation is not treated as a probe failure. The catalog cache is kept, and the last successful observation stays as the comparison baseline: a later zero silently restores eligibility, and a real zero-to-nonzero change still removes the target and alerts once. Evidence older than the failure or a configuration reload cannot re-enter a pool; the vendor re-observes instead. A failed probe for a vendor without free-only targets leaves its catalog caching unchanged.

Evidence is paused, and a new observation is required, only when the state directory, the enabled realms, `free_pool_aliases`, or an override key that vendor catalog requests actually read changes (machine salt, Trae `<instance-id>_ide_version(_code)`, WorkBuddy request headers and device token, Raccoon catalog and auth base URLs, CodeArts credit channel). Unrelated changes such as notification switches, log level, automatic tasks, and disabled models keep the evidence. Every pause leaves a line in the plugin log.

With `notify_alerts` and Webhook or SMTP configured, a zero-to-nonzero or zero-to-unknown transition sends one alert listing the affected model and aliases, including aliases that lost their last eligible billing target. Alerts are emitted per account scope whenever that account's rate leaves zero, even when the alias still has other free members; this is deliberately more conservative than "the alias has no eligible target left", and one model changing on several accounts sends one alert per account. A later recovery re-arms alerts. A first observation without a prior value only records the rate: it is not a change, writes no audit event, and sends no alert. Delivery uses the existing background retry and channel fallback. Rate observations and audit events persist in `state.json`, which remains compatible with older files.

`GET /v0/management/plugins/freetier/models/free-pools` reads a local snapshot. It requires CPA management authentication and returns `Cache-Control: no-store`. Anonymous callers, member credentials, and native proxy keys cannot read it.

| Field | Meaning |
| --- | --- |
| `schema_version` | Currently `1`. |
| `pools[]` | The `alias`, billing-eligible `members`, and `removed` targets. Read `/health` and `/models/availability` for live host and account health. |
| `members[]`, `removed[]` | `vendor_id`, official `model_id`, derived `account_id` for account-scoped observations, `rate`, UTC `changed_at`, and `reason`. Rate is decimal text or `null` when unknown. Removal reasons include `rate_unverified`, `rate_unknown`, `rate_nonzero`, `disabled`, and `alias_conflict`. |
| `audit[]` | Up to 100 recent changes, newest first. Includes `vendor_id`, `model_id`, optional `account_id`, `previous_rate`, `rate`, UTC `at`, `reason`, `aliases`, and `empty_aliases`. Audit rates use an empty string for unknown. Recovery uses `rate_restored`. The local state keeps only the 500 most recent events; anything beyond that is trimmed on append and on load. |

### 4. Account Aliases

The Account column in the account overview shows the nickname/email returned by upstream by default; some platforms only provide an immutable default nickname, making multiple accounts hard to distinguish. Click the name in that column or the `✎` icon to set a custom alias; the editor prefills the current name, and the display order becomes **alias → upstream nickname/email → file name → account ID**. Saving an empty value or entering the original name counts as no alias (the record is cleared and the upstream name is used); behavior is unchanged when no alias is set.

Aliases are recorded by **account identity** (the credential file name, i.e. the `account_aliases` key in `state.json`), unrelated to upstream nickname or token, so aliases survive token refresh and re-login that writes back to the same credential file.

### 5. Batch Tasks and Rate Limits

The console's **Run tasks** action executes check-in, growth tasks, activity perks, etc. for the selected accounts in order. A few behavioral conventions:

- **Already-claimed items are not repeated errors**: when a vendor answers "already claimed / already checked in / no such task", it is skipped as a normal status, not counted as a failure, and does not appear in the summary details.
- **Stop immediately on 429**: after the first 429 for an account, remaining tasks are not attempted (upstream risk control is per account, so longer retry intervals do not help); remaining tasks are marked "upstream rate limited (429), remaining tasks skipped", and the summary keeps only one real error.
- **Account-level cooldown**: after hitting a rate limit, the account enters a 10-minute cooldown (recorded as `rate_limited_until` in `state.json`). Running batch tasks again during the cooldown skips it and states "until HH:MM"; it recovers automatically when the cooldown expires, with no manual intervention.
- The result summary lists only problems that actually need attention; `already claimed / already checked in / no such task / remaining tasks skipped` count only toward the "not executed" total and do not take detail lines.

### 6. Check-in Daily Reports and Alerts

The plugin can push a daily check-in report after each automated check-in run and send alerts for abnormal states via **Webhook** (Feishu / WeCom / Telegram or generic JSON) or **SMTP email**. Settings live under `plugins.configs.freetier` in `config.yaml` or in the console "Runtime settings" panel (console values override YAML; Webhook URLs and SMTP passwords are only echoed as masked values and are scrubbed from logs and errors).

- **Daily report**: success / already / failed / incomplete account counts, failure reasons, per-account credits and remaining quota (best-effort lookup, omitted on failure), optionally with today's check-in history summary.
- **Alerts**: check-in failures, "no check-in activity" responses, tokens about to expire (`notify_token_expiry_days`), and 429 cooldown. The same anomaly is reported once per `notify_dedup_minutes` window (default 60 minutes) to avoid retry spam; token expiry alerts are capped at once per account per day.
- **Failure isolation**: notifications are sent in the background; failures are logged and retried automatically. When both Webhook and SMTP are configured, delivery through either channel succeeds; total failure never affects check-in or task flows and rolls back the dedupe mark so the alert can be resent within its window (and the daily report can be resent the same day). Leaving the SMTP password blank in the console keeps the saved password; tick "Clear saved password" to remove it.
- **No outbound requests when unconfigured**: leaving channel URLs/hosts empty makes no external requests and keeps the previous behavior.

### 7. Member Invitations and Access Revocation

On CPA v8.1.27 or a compatible version, set `plugins.configs.freetier.members_enabled` to `true` and restart CPA. Keep at least one independent native proxy key in `access.api-keys` so CPA still requires proxy authentication when the plugin is disabled or unloaded. If the optional AI Studio WebSocket endpoint is enabled, also turn on CPA's `oauth.providers.aistudio.ws-auth`. Use the separate CPA management key to open **Members** in the console.

- Invite members by unique display name. Leading and trailing whitespace and case differences are ignored. Each instance keeps up to 200 records, including revoked members.
- The key is shown once when issued. Share it through a secure channel. Use `Authorization: Bearer <member key>`, `X-Api-Key`, or `X-Goog-Api-Key` on CPA's authenticated model routes. Keep member keys out of `access.api-keys` and URLs.
- Disabling blocks new requests and can be reversed. Revocation is permanent. Reissuing invalidates the old key immediately and preserves the member ID and CPA `CallerScope`. CPA rejects inactive keys before routing, and the plugin rechecks member status on routes that support interception. In-flight requests that passed the applicable checks can finish.
- Member identities, statuses, model grants and key digests live in `<state_dir>/members.json`. Keep the current state directory. Restoring an older snapshot may restore its access decisions.

The following routes require CPA management authentication and return JSON with `Cache-Control: no-store`. The prefix is `/v0/management/plugins/freetier`.

| Method and path | Request and result |
| --- | --- |
| `GET /members` | Returns a `members` array with `id`, `display_name`, `status` and optional `allowed_models` |
| `POST /members` | Send `{"display_name":"Engineering on-call","allowed_models":["ds-v4.1-flash"]}` and receive 201, `member` and the one-time `api_key` |
| `POST /members/status` | Send `id` and `status` (`active`, `disabled` or `revoked`) and receive the updated `member` |
| `POST /members/rotate` | Send `id` and optional `allowed_models` and receive `member` and the one-time `api_key` |

Invitations and rotations accept an optional `allowed_models` array of up to 128 unique public model IDs (including aliases), up to 256 bytes per ID. Requests are limited to 4096 bytes. Old records and omitted grants allow all enabled models from this plugin. An empty array grants none. A nonempty array restricts access to the listed IDs. Null, unknown and duplicate fields are rejected. **Omitting the grant on API key rotation restores access to all enabled models.** Resubmit the list to keep it. The management console preselects the current grant and applies changes on reissue.

An empty list returns `{"members":[]}`. A duplicate invitation or action on a revoked member returns 409. A missing member returns 404. Member management and member authentication fail when the state file is unavailable. Disable member access before downgrading to an older plugin that would ignore the model grants.

### 8. Member client setup

1. Enable member access, then share the member workspace link from the Members panel separately from the one-time key. Use a trusted HTTPS origin or a loopback address for local development. Never put keys in links.
2. Open `/v0/resource/plugins/freetier/connect` and sign in with your member key. The in-memory session lasts 15 minutes in this tab. Reloading, signing out, key rotation and CPA restarts require a new sign-in. Disabling or revoking access blocks subsequent requests.
3. Select **Get started** on Overview or choose a model in the catalog. Client setup shows your deployment’s `/v1` address. Only assigned, registered models with an enabled `freetier` credential and an enabled catalog entry appear. Use exportable IDs without whitespace, control characters, commas or braces. If none appear, ask the administrator to assign or enable a model and refresh.
4. Check the address and model before copying or downloading. OpenCode 2.x, cc-switch and the direct API script reference your local `QUOTA_HUB_KEY` environment variable. Enter the key locally in Cherry Studio or Magpie. Exports contain no member key.
5. Copy the minimal request from **Verify a request**. Set `QUOTA_HUB_KEY` in your local shell and check the base URL and selected model. Run the request and select **I verified the connection** after you receive HTTP 200. The workspace shows an example response and troubleshooting for 401, 404, 429, and connection failures. This version provides a manual example. Automatic verification will return when CPA can disable redirects. [Issue #25](https://github.com/WhyByDefault/quota-hub/issues/25)

Member keys see only authorized models in `GET /v1/models` and model detail responses. Model checks cover Chat Completions, Completions, Messages, Responses, Codex Responses and Gemini generation and counting. Member keys are denied on other endpoints, including WebSockets and other catalogs. Native proxy keys retain CPA behavior. Workspace sessions cannot be used as proxy keys. Personal usage and call history are unavailable. The plugin embeds the [workspace build](web/README.md) and requires no Node.js installation at runtime.

With `eceasy/cli-proxy-api:v8.1.27` and `golang:1.26.10` cached locally, run `./tests/e2e/members_http.sh` to check management authentication, model scope, client setup, rejection before upstream execution, rotation, revocation and restart. CI prepares the images before running the isolated test. The test publishes no ports and uses a loopback upstream inside the container.

## Configuration

The following common settings can be configured under `plugins.configs.freetier` in the host `config.yaml` (most runtime settings can be adjusted directly on the console page and take effect immediately):

| Key | Type | Default | Description |
| --- | --- | --- | --- |
| `enabled_realms` | string | `cn,global` | Enabled regions (`cn` / `global`) |
| `auto_checkin` | bool | `true` | Automated daily check-in switch (console toggle takes precedence; when disabled, scheduled automatic check-in is skipped and `auto_checkin_at` is not merged into the check-in schedule) |
| `auto_checkin_at` | string | `10:00` | Daily check-in time (`HH:MM`, local time). Scheduled precisely at minute granularity and DST-aware (if the target minute is skipped by a DST jump, it is deferred to the first valid minute after it); merged into the effective check-in schedule as a union only when `auto_checkin` is enabled |
| `auto_tasks` | bool | `true` | Automated daily tasks switch |
| `auto_raccoon_daily_grant` | bool | `true` | Raccoon "daily points" task switch: calls the web `setting_info` endpoint once daily to trigger the server to grant that day's daily points (idempotent; already granted points are not repeated; runs at 08:00 by default) |
| `codearts_credit_enabled` | bool | `false` | Explicitly enable CodeArts credit inference (consumes account credits); default welfare channel, no automatic switching on failure. Refresh model catalog after changing |
| `disabled_models` | string / list | empty | Disabled model list (`vendor:model` or bare name, merged with console checkboxes) |
| `cost_priority_routing` | bool | `true` | In a shared model pool, prefer known free channels, then unknown rates, then known positive rates in ascending order. CLIProxyAPI balances channels within a tier and controls retries. |
| `image_aware_routing` | bool | `true` | For image requests, require declared image support on freetier channels. A freetier pool with no available image channel returns HTTP 400 (`image_input_unsupported`). |
| `members_enabled` | bool | `false` | Enables member authentication, management and the member workspace (CPA v8.1.27 or compatible). |
| `extra_models` | string | empty | Additional model names to register (comma-separated) |
| `state_dir` | string | `~/.freetier-plugin` | State and cache directory (explicit configuration wins; when unset, falls back in order to env `FREETIER2API_PLUGIN_HOME`, `~/.cli-proxy-api/freetier` (if `~/.cli-proxy-api` exists), and `~/.freetier-plugin`; if the user home directory is unavailable, falls back to `.freetier-plugin` under the system temp directory) |
| `log_level` | string | `info` | Log level: `debug` / `info` / `error` |
| `log_to_file` | bool | `false` | Also write logs to `<state_dir>/logs/`, one file per day |
| `log_to_host` | bool | `true` | Mirror plugin logs into the host `main.log` so they show up in the CLIProxyAPI panel log page |
| `host_log_file` | string | auto-detect | Host log file path. Empty means derive `<base>/auths/logs/main.log` or `<base>/logs/main.log` from `state_dir`; disabled when neither exists |
| `host_log_level` | string | `info` | Minimum level mirrored to the host log: `debug` / `info` / `error` |
| `notify_webhook_url` | string | empty | Webhook URL (Feishu / WeCom / Telegram / generic JSON); empty disables Webhook |
| `notify_webhook_type` | string | `auto` | Webhook format: `auto` (detect by host) / `feishu` / `wecom` / `telegram` / `generic` |
| `notify_telegram_chat_id` | string | empty | Telegram target chat_id (required when `notify_webhook_type` is `telegram` or auto-detected as Telegram) |
| `notify_smtp_host` | string | empty | SMTP server host; empty disables email |
| `notify_smtp_port` | int | `587` | SMTP port |
| `notify_smtp_tls` | string | `starttls` | SMTP encryption: `starttls` / `ssl` / `none` (`none` only allows anonymous relays without auth; a username is rejected to avoid sending the password in plaintext) |
| `notify_smtp_username` | string | empty | SMTP username |
| `notify_smtp_password` | string | empty | SMTP password / app password (masked on display, scrubbed from logs) |
| `notify_smtp_from` | string | empty | Sender address (falls back to `notify_smtp_username`) |
| `notify_smtp_to` | string | empty | Recipient list (comma / semicolon separated) |
| `notify_daily_report` | bool | `true` | Push a daily check-in report after each automated check-in run |
| `notify_alerts` | bool | `true` | Enable anomaly alerts (check-in failures / no check-in activity / expiring tokens / 429 cooldown) |
| `notify_include_history` | bool | `false` | Include each account's daily check-in history summary in the report |
| `notify_dedup_minutes` | int | `60` | Dedupe window for the same alert in minutes (0 falls back to default) |
| `notify_token_expiry_days` | int | `3` | Days ahead to warn about expiring tokens (0 falls back to default) |
| `health_max_cooldown_minutes` | int | `360` | Plugin backoff cap and final stage duration, 1–10080 minutes. Longer upstream `Retry-After` values still apply. |
| `model_probe_timeout_seconds` | int | `15` | Per-target on-demand probe timeout, 1–60 seconds. |
| `model_probe_concurrency` | int | `3` | Maximum concurrent probes across all batches per plugin instance, 1–8. |

## Project Architecture

```text
web/                      React + TypeScript member workspace built with Vite into internal/admin/memberweb/
package main / cgo        C ABI entry (main.go / cgo.go)
  └─ internal/app         composition root and ABI adapter (lifecycle, RPC dispatch, five capability groups)
       ├─ internal/admin    management API: HTTP routing/response + global config + model catalog + console page
       ├─ internal/tasks    vendor-neutral task catalog, scheduler, queue and execution engine
       ├─ internal/auth     account enumeration/dedup/batch execution/quota formatting + login session registry
       ├─ internal/catalog  model snapshot persistence helper package (currently only Configure is called by internal/app/config.go; actual model cache persistence goes through state.json)
       ├─ internal/vendors/<name>   provider protocol and adapter layer (single package; directory names must start with a lowercase letter and contain only lowercase letters/digits; closed filename whitelist)
       │    ├─ adapter.go           [required] core.Vendor implementation + Instances/Configure/Match + ConfigFields
       │    ├─ chat.go              [required] protocol endpoints/signing/request headers/payload transforms/transport/Chat/ChatStream/SSE
       │    ├─ credential.go        [required] credential parsing/ownership/storage JSON merge/device identity/credential helpers (does not call host write-back directly; refresh write-back orchestrated by internal/tasks + internal/app; login/import/enable-disable saves handled by internal/admin)
       │    ├─ models.go            [required] model catalog fetch/upstream probing and rate parsing (cache and fallback uniformly managed by internal/admin + state.json)
       │    ├─ errors.go            [required] upstream error classification and retryability
       │    ├─ login.go             [required] AuthMode + login flows + refresh (exactly one)
       │    ├─ tasks.go             [optional] quota/check-in/plan claim/tasks/daily rewards/account profile
       │    ├─ clientid.go          [optional] third-party client identity signature normalization
       │    ├─ trials.go            [optional] trial model expiry pruning (counted from first use, persisted locally)
       │    ├─ *_test.go            [as needed] beside the source; live tests use *_live_test.go
       │    └─ assets/              [as needed] go:embed resources
       └─ internal/core            vendor-neutral contracts (Vendor, capability interfaces, registry, credentials, error classification)
```

- Production code in vendor packages may only import the internal packages `catalog` (model snapshot) + `core` (contracts) + `hostbridge` (host communication) + `logger` (logging), not one more; the standard library and `cpasdk` remain available, and `tests/integration` and `tests/live` may directly import internal packages for integration tests as needed.
- `internal/core` depends only on `cpasdk` and the standard library; `internal/app` is the top layer, and only `internal/app/vendors.go` may import concrete vendors.
- Every new internal package must explicitly declare its layer boundary (`layerRules` / `internalPackages`).
- Root-package (C ABI) unit tests live beside the source (`cgo_test.go`; host-memory / read-only-page cases in `cgo_hostbuffer_test.go` on POSIX), not under `tests/`.

## Acknowledgments and Source

This project originates from and evolves independently based on the upstream **[cxy2730/CLIProxyAPI-freetier2api-plugin](https://github.com/cxy2730/CLIProxyAPI-freetier2api-plugin)** (MIT), retaining its open-source attribution and core plugin architecture. The current quota-hub repository is licensed under the MIT License; see [LICENSE](LICENSE).

In addition, the host contracts, parts of the provider protocol research, and model metadata reference or derive from the following open-source projects; our thanks to them:

- **[router-for-me/CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)** (MIT): host plugin ABI/API contracts (`cpasdk/`) and HTTP/SSE bridge design.
- **`Sliverkiss/workbuddy2api`** (original repository no longer accessible) and **[linguo2625469/workbuddy2api-panel](https://github.com/linguo2625469/workbuddy2api-panel)** (MIT): WorkBuddy protocol adaptation, prompt sanitization, and daily task system reference.
- **[aimod-cc/Agent2API](https://github.com/aimod-cc/Agent2API)**: AutoClaw and Raccoon protocol adaptation (header set/signing, proxy channel, authorization login, model catalog, points and check-in semantics) reference.

## Contributing

Issues and PRs are welcome; before developing, please read the architecture guards and build constraints in [AGENTS.md](AGENTS.md).

## License

[MIT](LICENSE)
