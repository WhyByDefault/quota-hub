"""用真实 CPA、本地模拟上游和合成凭证验证成员 HTTP 行为。"""

import hashlib
import http.client
import json
import subprocess
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path


ADMIN_KEY = "offline-admin-fixture"
NATIVE_KEY = "offline-native-fixture"
MEMBERS_PATH = "/v0/management/plugins/freetier/members"
UPSTREAM_ERRORS_PATH = "/v0/management/plugins/freetier/upstream-errors"
HEALTH_PATH = "/v0/management/plugins/freetier/health"
AVAILABILITY_PATH = "/v0/management/plugins/freetier/models/availability"
PROBES_PATH = "/v0/management/plugins/freetier/models/probes"
PRIVATE_ERROR_TEXT = "synthetic-private-upstream-detail"
CHAT_PATH = "/v1/chat/completions"
UPSTREAM_PREFIX = "/autoclaw-proxy/proxy/"
MODEL = "autoclawcn-fixture-model"
OTHER = "autoclawcn-other-model"
CLINE_OFFICIAL = "fixture/connection-model"
CLINE_MODEL = "cline-" + CLINE_OFFICIAL
CLINE_CHAT = "/cline/chat/completions"
CLINE_REDIRECT = "/cline/redirect-target"
HOST_PORT = 18317
CONNECT = "/v0/resource/plugins/freetier/connect"
BASE = f"http://127.0.0.1:{HOST_PORT}/v1"


class Upstream(ThreadingHTTPServer):
    def __init__(self):
        super().__init__(("127.0.0.1", 0), UpstreamHandler)
        self.calls = 0
        self.balance_calls = 0
        self.last_request = None
        self.lock = threading.Lock()
        self.stream_started = threading.Event()
        self.release_stream = threading.Event()
        self.redirect_status = None
        self.failure_status = None
        self.failure_code = "synthetic-private-code"
        self.hold_headers = False
        self.headers_pending = threading.Event()
        self.headers_canceled = threading.Event()
        self.hold_probe_response = False
        self.probe_closed = threading.Event()

    def chat_count(self):
        with self.lock:
            return self.calls


class UpstreamHandler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def send_json(self, payload, status=200):
        raw = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        try:
            self.wfile.write(raw)
        except (BrokenPipeError, ConnectionResetError):
            # CPA 结束时会取消仍在读的目录请求。
            pass

    def do_GET(self):
        if self.path == "/agent-assetmgr/api/v2/wallets?biz_app_id=autoclaw":
            with self.server.lock:
                self.server.balance_calls += 1
            self.send_json({"code": 0, "data": {"total_balance": 100}})
            return
        if self.path == "/cline/ai/cline/recommended-models":
            self.send_json({"free": [{"id": model, "name": "Fixture", "maxOutputTokens": 1024}
                                     for model in (CLINE_OFFICIAL, "fixture/other-model")]})
            return
        if self.path != UPSTREAM_PREFIX + "autoclaw-model-config":
            self.send_error(404)
            return
        self.send_json({"models": [{
            "id": model, "name": "Fixture", "contextWindow": 8192,
            "maxTokens": 1024, "input": ["text"],
        } for model in ("fixture-model", "other-model")]})

    def do_POST(self):
        # 每次 POST 都计数，即使负向场景意外打到错误的上游路径。
        with self.server.lock:
            self.server.calls += 1
        if self.path not in (UPSTREAM_PREFIX + "autoclaw/v1/chat/completions", CLINE_CHAT, CLINE_REDIRECT):
            self.send_error(404)
            return
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.server.last_request = request
        if self.server.hold_headers:
            self.server.headers_pending.set()
            self.connection.settimeout(5)
            try:
                if not self.connection.recv(1):
                    self.server.headers_canceled.set()
            except ConnectionResetError:
                self.server.headers_canceled.set()
            except TimeoutError:
                pass
            return
        if self.path == CLINE_CHAT and self.server.redirect_status:
            self.send_response(self.server.redirect_status)
            self.send_header("Location", CLINE_REDIRECT)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        if self.server.failure_status:
            self.send_json({
                "error": {"code": self.server.failure_code, "message": PRIVATE_ERROR_TEXT},
            }, self.server.failure_status)
            return
        reply = {"id": "chatcmpl-fixture", "created": 1, "model": "fixture-model"}
        if not request.get("stream"):
            self.send_json({
                **reply,
                "object": "chat.completion",
                "choices": [{"index": 0, "message": {"role": "assistant", "content": "fixture-ok"},
                             "finish_reason": "stop"}],
                "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
            })
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        self.send_chunk(reply, "fixture-start", None)
        self.server.stream_started.set()
        if self.server.hold_probe_response:
            self.connection.settimeout(5)
            try:
                if not self.connection.recv(1):
                    self.server.probe_closed.set()
            except ConnectionResetError:
                self.server.probe_closed.set()
            except TimeoutError:
                pass
            return
        if self.server.release_stream.wait(timeout=45):
            self.send_chunk(reply, "fixture-finish", "stop")
            self.wfile.write(b"data: [DONE]\n\n")

    def send_chunk(self, reply, content, finish):
        chunk = {
            **reply,
            "object": "chat.completion.chunk",
            "choices": [{"index": 0, "delta": {"role": "assistant", "content": content},
                         "finish_reason": finish}],
        }
        self.wfile.write(b"data: " + json.dumps(chunk).encode() + b"\n\n")
        self.wfile.flush()


def prepare_fixture(upstream_port, image_aware=False):
    Path("config.yaml").write_text(f"""\
config-version: 8
server:
  host: "127.0.0.1"
  port: {HOST_PORT}
management:
  allow-remote: false
  secret-key: "{ADMIN_KEY}"
  disable-control-panel: true
access:
  api-keys: ["{NATIVE_KEY}"]
routing:
  retry:
    request-retry: 2
    max-retry-credentials: 0
    max-retry-interval: 1
oauth:
  auth-dir: "/probe/auths"
observability:
  logs:
    logging-to-file: false
    request-log: false
plugins:
  enabled: true
  dir: "/probe/plugins"
  configs:
    freetier:
      enabled: true
      state_dir: "/probe/state"
      enabled_realms: "cn,global"
      members_enabled: true
      image_aware_routing: {str(image_aware).lower()}
      cost_priority_routing: false
      auto_checkin: false
      auto_tasks: false
      model_probe_concurrency: 1
      model_probe_timeout_seconds: 2
      auto_raccoon_daily_grant: false
      log_to_host: false
      autoclawcn_base_url: "http://127.0.0.1:{upstream_port}"
      cline_base_url: "http://127.0.0.1:{upstream_port}/cline"
""", encoding="utf-8")
    Path("auths/autoclawcn-test.json").write_text(json.dumps({
        "type": "freetier", "vendor": "autoclawcn", "realm": "cn",
        "uid": "test", "accessToken": "offline-upstream-fixture", "expiresAt": 9999999999,
    }), encoding="utf-8")
    for account in ("a", "b"):
        Path(f"auths/cline-{account}.json").write_text(json.dumps({
            "type": "freetier", "vendor": "cline", "accountId": account,
            "accessToken": f"offline-cline-fixture-{account}", "expiresAt": 9999999999,
        }), encoding="utf-8")


@contextmanager
def running_host(expected_models=(MODEL, CLINE_MODEL)):
    # 日志用于扫描凭证泄漏，避免在断言失败时输出原始宿主日志或响应。
    with Path("host.log").open("ab") as log:
        host = subprocess.Popen(
            ["./CLIProxyAPI", "-config", "/probe/config.yaml"],
            stdout=log, stderr=subprocess.STDOUT,
        )
    try:
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            assert host.poll() is None, f"CPA 启动失败，退出码 {host.returncode}"
            try:
                status, _, body = http_request("GET", "/v1/models", NATIVE_KEY, timeout=1)
                if status == 200 and set(expected_models).issubset(row["id"] for row in json.loads(body)["data"]):
                    break
            except (OSError, http.client.HTTPException):
                pass
            time.sleep(0.1)
        else:
            raise AssertionError("CPA 未注册模拟模型")
        yield
    finally:
        if host.poll() is None:
            host.terminate()
        try:
            host.wait(timeout=10)
        except subprocess.TimeoutExpired:
            host.kill()
            host.wait()


def http_request(method, path, key=None, body=None, timeout=10, extra_headers=None):
    headers = dict(extra_headers or {})
    if body is not None:
        headers["Content-Type"] = "application/json"
        if not isinstance(body, str):
            body = json.dumps(body)
    if key:
        headers["Authorization"] = "Bearer " + key
    conn = http.client.HTTPConnection("127.0.0.1", HOST_PORT, timeout=timeout)
    try:
        conn.request(method, path, body, headers)
        response = conn.getresponse()
        return response.status, response.getheader("Cache-Control"), response.read()
    finally:
        conn.close()


def management(label, method, expected, suffix="", body=None, key=ADMIN_KEY):
    status, cache_control, raw = http_request(method, MEMBERS_PATH + suffix, key, body)
    assert status == expected, f"{label}: HTTP {status}，预期 {expected}"
    if key == ADMIN_KEY:
        assert cache_control == "no-store", f"{label}: 缺少 no-store"
    return json.loads(raw)


def chat(key, stream=False, model=MODEL):
    return http_request("POST", CHAT_PATH, key, {
        "model": model,
        "messages": [{"role": "user", "content": "fixture"}],
        "stream": stream,
    }, timeout=30 if stream else 10)


def check_chat(upstream, label, key, expected):
    before = upstream.chat_count()
    status, _, raw = chat(key)
    assert status == expected, f"{label}: HTTP {status}，预期 {expected}"
    attempts = upstream.chat_count() - before
    assert attempts == int(expected == 200), f"{label}: 上游请求次数为 {attempts}"
    if expected == 200:
        assert b"fixture-ok" in raw, f"{label}: 未收到模拟上游响应"


def check_listing(member):
    listing = management("读取列表", "GET", 200)
    assert listing == {"members": [member]}, "列表应精确返回公开成员字段"


def change_status(member, status, expected=200):
    result = management("变更成员状态", "POST", expected, "/status", {
        "id": member["id"], "status": status,
    })
    if expected == 200:
        assert result == {"member": {**member, "status": status}}, "状态响应应省略凭证"


def check_inflight_stream(upstream, member, key):
    before = upstream.chat_count()
    with ThreadPoolExecutor(max_workers=1) as executor:
        stream = executor.submit(chat, key, True)
        try:
            assert upstream.stream_started.wait(timeout=10), "SSE 未到达模拟上游"
            assert upstream.chat_count() == before + 1, "SSE 应只有一次上游请求"
            change_status(member, "disabled")
            check_chat(upstream, "禁用期间的新请求", key, 403)
        finally:
            upstream.release_stream.set()
        status, _, body = stream.result(timeout=10)
        assert status == 200 and all(
            chunk in body for chunk in (b"fixture-start", b"fixture-finish", b"data: [DONE]")
        ), "禁用前已进入上游的 SSE 应完整结束"


def verify_members(upstream):
    with running_host():
        created = management("邀请", "POST", 201, body={"display_name": "Alice"})
        member, first_key = created["member"], created["api_key"]
        assert set(member) == {"id", "display_name", "status"}, "邀请返回了额外成员字段"
        assert member["id"] and member["status"] == "active", "邀请未创建有效成员"
        assert first_key.startswith("qh-member-"), "邀请未签发成员凭证"
        check_chat(upstream, "首次签发", first_key, 200)
        for label, key in (("无管理密钥", None), ("有效成员凭证", first_key), ("原生代理凭证", NATIVE_KEY)):
            management(label, "GET", 401, key=key)
        check_listing(member)
        for label, key in (("无管理密钥", None), ("有效成员凭证", first_key), ("原生代理凭证", NATIVE_KEY)):
            management(label, "POST", 401, "/status", {"id": member["id"], "status": "revoked"}, key=key)
        check_listing(member)
        management("重复邀请", "POST", 409, body={"display_name": " alice "})

        rotated = management("重新签发", "POST", 200, "/rotate", {"id": member["id"]})
        next_key = rotated["api_key"]
        assert rotated["member"] == member and next_key != first_key, "重新签发应保留成员并替换凭证"
        check_listing(member)
        check_chat(upstream, "轮换后的旧凭证", first_key, 401)
        check_chat(upstream, "轮换后的新凭证", next_key, 200)

        check_inflight_stream(upstream, member, next_key)
        change_status(member, "active")
        check_chat(upstream, "恢复访问", next_key, 200)
        change_status(member, "revoked")
        change_status(member, "revoked", expected=409)
        check_chat(upstream, "已撤销", next_key, 403)
        check_chat(upstream, "撤销后的原生代理凭证", NATIVE_KEY, 200)

    revoked = {**member, "status": "revoked"}
    with running_host():
        check_listing(revoked)
        check_chat(upstream, "重启后的已撤销凭证", next_key, 403)
        check_chat(upstream, "重启后的轮换旧凭证", first_key, 401)
        check_chat(upstream, "重启后的原生代理凭证", NATIVE_KEY, 200)
        raw_state = Path("state/members.json").read_text(encoding="utf-8")
        assert all(key not in raw_state for key in (first_key, next_key)), "成员文件含明文凭证"
        digest = hashlib.sha256(next_key.encode()).hexdigest()
        assert json.loads(raw_state) == {
            "version": 1, "members": [{**revoked, "key_digest": digest}],
        }, "成员文件应只保留当前凭证摘要"

    host_log = Path("host.log").read_bytes()
    assert all(key.encode() not in host_log for key in (first_key, next_key)), "宿主日志含明文成员凭证"


def portal(action, key, expected=200, sequence=None):
    headers = {"X-Quota-Hub-Base": BASE}
    if sequence is not None:
        headers["X-Quota-Hub-Verify"] = str(sequence)
    status, cache, raw = http_request("GET", CONNECT + "/" + action, key, extra_headers=headers, timeout=30)
    label = action.split("?")[0]
    assert status == expected, f"接入 {label} HTTP {status}，预期 {expected}"
    assert cache == "no-store", f"接入 {label} 缺少 no-store"
    assert not key or key.encode() not in raw, f"接入 {label} 回显了凭证"
    return json.loads(raw)


def member_models(key):
    status, cache, raw = http_request("GET", "/v1/models", key)
    assert status == 200 and cache == "no-store", f"成员模型列表 HTTP {status} 或缓存控制错误"
    return [m["id"] for m in json.loads(raw)["data"]]


def verify_connect(upstream):
    with running_host():
        for suffix, marker in (("", b"./connect.js"), (".js", b"Quota Hub"), (".css", b".connection"),
                             (".license.txt", b"MIT License")):
            status, cache, data = http_request("GET", CONNECT + suffix)
            assert status == 200 and cache == "no-store" and marker in data, "工作台嵌入资源不可用"
        for asset, marker in (("health", b"?workspace=js"), ("css", b".doctor"), ("js", b"health/settings")):
            status, cache, data = http_request("GET", CONNECT.removesuffix("connect") + "console?workspace=" + asset)
            assert status == 200 and cache == "no-store" and marker in data, "健康工作台嵌入资源不可用"
        a = management("限定邀请", "POST", 201, body={"display_name": "Casey", "allowed_models": [MODEL]})
        b = management("其他成员", "POST", 201, body={"display_name": "Lee", "allowed_models": [OTHER]})
        key = a["api_key"]
        other_key = b["api_key"]
        token = portal("login", key)["token"]
        portal("login", NATIVE_KEY, 401)
        portal("login", ADMIN_KEY, 401)
        portal("me", key, 401)
        portal("me?id=" + b["member"]["id"], token, 400)
        me = portal("me", token)
        assert me["display_name"] == "Casey" and me["base_url"] == BASE
        assert [m["id"] for m in me["models"]] == [MODEL], "成员目录未取交集"
        assert not any(s in json.dumps(me) for s in ("Lee", OTHER, b["member"]["id"], other_key, key))
        assert member_models(key) == [MODEL] and member_models(other_key) == [OTHER]
        for name in ("X-Api-Key", "X-Goog-Api-Key"):
            status, cache, data = http_request("GET", "/v1/models", extra_headers={name: key})
            assert status == 200 and cache == "no-store" and [x["id"] for x in json.loads(data)["data"]] == [MODEL]
        status, _, raw = http_request("GET", "/v1/models", NATIVE_KEY)
        assert status == 200 and {MODEL, OTHER}.issubset(m["id"] for m in json.loads(raw)["data"])
        assert http_request("GET", "/v1/models/" + OTHER, key)[0] == 404
        assert http_request("GET", "/v1/models/" + MODEL, key)[0] == 200
        assert http_request("GET", "/v1/models", token)[0] == 401
        assert http_request("GET", "/v1beta/models", key)[0] == 403
        for credential in (key, token):
            status, cache, content = http_request("GET", CONNECT.removesuffix("connect") + "console", credential)
            assert status == 403 and cache == "no-store" and b"memberPanel" not in content
            for endpoint in ("members", "clients/export", "models", "doctor"):
                status, _, _ = http_request("GET", "/v0/management/plugins/freetier/" + endpoint, credential)
                assert status == 401, f"管理接口 {endpoint} 应拒绝成员身份，HTTP {status}"
            # 交替验证管理身份仍可访问，防止把 CPA 连续失败封锁误判为权限隔离。
            management("管理员回读", "GET", 200)
        for client in ("opencode", "cherry-studio", "cc-switch", "magpie", "api"):
            export = portal(f"export?model={MODEL}&client={client}", token)
            assert MODEL in export["content"] and OTHER not in json.dumps(export)
            assert key not in export["content"] and other_key not in export["content"]
        before = upstream.chat_count()
        portal("export?client=api&model=" + OTHER, token, 403)
        portal("verify?client=api&model=" + OTHER, token, 403)
        assert chat(key, model=OTHER)[0] == 403
        assert chat(other_key, model=MODEL)[0] == 403
        for route, body in (
            ("/v1/completions", {"model": OTHER, "prompt": "fixture"}),
            ("/v1/responses", {"model": OTHER, "input": "fixture"}),
            ("/v1/messages", {"model": OTHER, "messages": [{"role": "user", "content": "fixture"}], "max_tokens": 1}),
            ("/v1/messages/count_tokens", {"model": OTHER, "messages": [{"role": "user", "content": "fixture"}]}),
            (f"/v1beta/models/{OTHER}:generateContent", {"contents": [{"parts": [{"text": "fixture"}]}]}),
            (f"/v1beta/models/{OTHER}:countTokens", {"contents": [{"parts": [{"text": "fixture"}]}]}),
        ):
            status, _, _ = http_request("POST", route, key, body)
            assert status == 403, f"未授权模型在 {route} 收到 HTTP {status}"
        assert chat(token)[0] == 401
        assert upstream.chat_count() == before, "拒绝请求触达了上游"
        guide = portal("verify?client=api&model=" + MODEL, token)
        assert guide == portal("export?client=api&model=" + MODEL, token)
        assert '"max_tokens":1' in guide["content"]
        assert upstream.chat_count() == before, "读取最小调用示例时不应出站"
        change_status(a["member"], "disabled")
        assert portal("me", token, 403)["code"] == "disabled"
        assert portal("login", key, 403)["code"] == "disabled"
        assert portal("verify?client=api&model=" + MODEL, token, 403)["code"] == "disabled"
        change_status(a["member"], "active")
        portal("me", token, 401)
        restored = portal("login", key)["token"]
        rotated = management("轮换为无权限", "POST", 200, "/rotate",
                             {"id": a["member"]["id"],"allowed_models": []})
        empty_key = rotated["api_key"]
        portal("me", restored, 401)
        empty_token = portal("login", empty_key)["token"]
        assert portal("me", empty_token)["models"] == [] and member_models(empty_key) == []
        portal("export?client=api&model=" + MODEL, empty_token, 403)
        assert portal("verify?client=api&model=" + MODEL, empty_token, 403)["code"] == "model_unavailable"
        assert chat(empty_key)[0] == 403
        assert upstream.chat_count() == before
    with running_host():
        portal("me", empty_token, 401)
        assert member_models(empty_key) == [] and member_models(other_key) == [OTHER]
        session = portal("login", other_key)["token"]
        change_status(b["member"], "revoked")
        assert portal("export?client=api&model=" + OTHER, session, 403)["code"] == "revoked"
        assert portal("login", other_key, 403)["code"] == "revoked"
        assert portal("verify?client=api&model=" + OTHER, session, 403)["code"] == "revoked"
        assert upstream.chat_count() == before
    for file in (Path("host.log"), Path("state/members.json"), *Path("logs").glob("*.log")):
        data = file.read_bytes()
        assert all(k.encode() not in data for k in (key, other_key, token, restored, empty_key, empty_token, session)), "日志或成员文件含凭证"


def verify_model_boundary(upstream):
    for image_aware in (False, True):
        prepare_fixture(upstream.server_port, image_aware)
        with running_host():
            invited = management("模型字段校验", "POST", 201,
                                 body={"display_name": f"model-field-{image_aware}", "allowed_models": [CLINE_MODEL]})
            key = invited["api_key"]
            before = upstream.chat_count()
            # 两处模型字段相同也必须拒绝。测试只使用该成员已授权的模型。
            for extra in (f'"model":"{CLINE_MODEL}"', f'"Model":"{CLINE_MODEL}"', f'"model_id":"{CLINE_MODEL}"'):
                raw = f'{{"model":"{CLINE_MODEL}",{extra},"messages":[{{"role":"user","content":"fixture"}}]}}'
                status, _, _ = http_request("POST", CHAT_PATH, key, raw)
                assert status == 400, f"图片感知={image_aware} 时应拒绝不明确的模型字段，实际 HTTP {status}"
                assert upstream.chat_count() == before, "模型字段不明确时不能访问上游"
            raw = f'{{"model":"{CLINE_MODEL}","model":"{CLINE_MODEL}","prompt":"fixture"}}'
            assert http_request("POST", "/v1/completions", key, raw)[0] == 400
            assert upstream.chat_count() == before, "兼容入口转换 JSON 前应拒绝不明确的模型字段"
            assert chat(key, model=CLINE_MODEL)[0] == 200
            assert upstream.chat_count() == before + 1 and upstream.last_request["model"] == CLINE_OFFICIAL
    print("PASS: 成员模型字段唯一性与实际出站模型（图片感知开、关）", flush=True)


def verify_guidance_ignores_upstream_redirects(upstream):
    with running_host():
        invited = management("手动验证", "POST", 201, body={
            "display_name": "verification-guide", "allowed_models": [CLINE_MODEL],
        })
        token = portal("login", invited["api_key"])["token"]
        action = "verify?client=api&model=" + CLINE_MODEL
        for status, language in ((307, "zh"), (308, "en")):
            upstream.redirect_status = status
            before = upstream.chat_count()
            try:
                # 旧版页面即使携带验证序号，也只会收到可复制的指引。
                guide = portal(action + "&lang=" + language, token, sequence=1)
                assert guide["id"] == "api" and guide["model"] == CLINE_MODEL and guide["base_url"] == BASE
                assert '${QUOTA_HUB_KEY:?' in guide["content"] and '"max_tokens":1' in guide["content"]
                assert BASE + "/chat/completions' -i" in guide["content"]
                assert invited["api_key"] not in guide["content"] and "latency_ms" not in guide
                assert portal("verify?client=api&model=" + OTHER, token, 403)["code"] == "model_unavailable"
                assert portal(action, None, 401)["code"] == "session_expired"
                assert upstream.chat_count() == before, f"配置 HTTP {status} 时验证入口触达了模拟上游"
            finally:
                upstream.redirect_status = None
    print("PASS: 同源 307/308 场景验证入口返回最小调用示例，两条路径均零上游 POST", flush=True)


def verify_upstream_errors(upstream):
    for upstream_status, code, action in (
        (400, "upstream_client", "check_request"),
        (429, "upstream_soft_rate", "wait_cooldown"),
        (401, "upstream_credential", "reauthenticate"),
    ):
        # 三种失败独立验证。冷却和人工恢复状态会跨 CPA 重启保留。
        state_path = Path("state/state.json")
        if state_path.exists():
            fixture = json.loads(state_path.read_bytes())
            fixture.pop("channel_health", None)
            state_path.write_text(json.dumps(fixture), encoding="utf-8")
        with running_host():
            invited = management("错误诊断成员", "POST", 201, body={
                "display_name": f"error-fixture-{upstream_status}", "allowed_models": [MODEL],
            })
            key = invited["api_key"]
            upstream.failure_status = upstream_status
            try:
                status, _, raw = chat(key)
            finally:
                upstream.failure_status = None
            assert status == upstream_status, f"HTTP {status}，预期 {upstream_status}"
            assert PRIVATE_ERROR_TEXT.encode() not in raw and b"synthetic-private-code" not in raw
            failure = json.loads(raw)["error"]
            assert failure["code"] == code and failure["action"] == action, (upstream_status, sorted(failure))
            request_id = failure["request_id"]
            assert request_id in failure["message"]
            assert "upstream_status" not in failure and "channel_id" not in failure and "upstream_code" not in failure
            path = UPSTREAM_ERRORS_PATH + "?request_id=" + request_id
            for unauthorized in (None, key, NATIVE_KEY):
                denied, _, content = http_request("GET", path, unauthorized)
                assert denied == 401 and b"records" not in content
            status, cache, raw = http_request("GET", path, ADMIN_KEY)
            assert status == 200 and cache == "no-store"
            payload = json.loads(raw)
            assert payload["schema_version"] == 1 and len(payload["records"]) == 1
            record = payload["records"][0]
            assert record["request_id"] == request_id and record["upstream_status"] == upstream_status
            assert record["vendor_id"] == "autoclawcn" and len(record["channel_id"]) == 64
            assert record["upstream_code"] is None and record["action"] == action
            assert record["occurred_at"].endswith("Z") and record["health"] != "unknown"
            status, _, summary = http_request("GET", UPSTREAM_ERRORS_PATH.replace("upstream-errors", "summary"),
                                              ADMIN_KEY)
            assert status == 200 and any(
                account["account_id"] == record["channel_id"] for account in json.loads(summary)["accounts"]
            ), "诊断渠道标识未能关联账号汇总"
            assert PRIVATE_ERROR_TEXT.encode() not in raw and b"autoclawcn-test" not in raw
            status, cache, raw = http_request("GET", HEALTH_PATH, ADMIN_KEY)
            assert status == 200 and cache == "no-store"
            health = json.loads(raw)
            assert health["schema_version"] == 1
            account_id = record["channel_id"]
            account = next(row for row in health["accounts"] if row["account_id"] == account_id)
            assert PRIVATE_ERROR_TEXT.encode() not in raw and key.encode() not in raw
            assert b"offline-upstream-fixture" not in raw and b"autoclawcn-test" not in raw
            if upstream_status == 429:
                assert account["status"] == "cooling_down" and account["cooldown_stage"] == 1
                assert account["next_probe_at"].endswith("Z") and account["last_error"]["upstream_code"] is None
            elif upstream_status == 401:
                assert account["status"] == "manual_required" and account["manual_reason"] == "reauthenticate"
            logs = Path("host.log").read_bytes()
            assert b"request_id=" + request_id.encode() in logs
            for log in (Path("host.log"), *Path("logs").glob("*.log")):
                contents = log.read_bytes()
                assert PRIVATE_ERROR_TEXT.encode() not in contents and b"synthetic-private-code" not in contents
    print("PASS: 上游 HTTP 400、401、429 的成员响应、管理诊断、关联日志和权限隔离", flush=True)
    return account_id


def verify_health_recheck(upstream, account_id):
    with running_host():
        key = management("健康诊断成员", "POST", 201, body={"display_name": "health-fixture"})["api_key"]
        free_path = "/v0/management/plugins/freetier/models/free-pools"
        for credential, extra in ((key, None), (ADMIN_KEY, {"X-Api-Key": key})):
            denied, cache, _ = http_request("GET", free_path, credential, extra_headers=extra)
            assert denied in (401, 403)
            if credential == ADMIN_KEY:
                assert cache == "no-store"
            allowed, cache, raw = http_request("GET", free_path, ADMIN_KEY)
            assert (allowed, cache) == (200, "no-store")
            assert json.loads(raw) == {"schema_version": 1, "pools": [], "audit": []}

        for unauthorized in (None, key, NATIVE_KEY):
            assert http_request("GET", HEALTH_PATH, unauthorized)[0] == 401
            assert http_request("POST", HEALTH_PATH + "/recheck", unauthorized, {"account_id": account_id})[0] == 401
            assert http_request("GET", HEALTH_PATH, ADMIN_KEY)[0] == 200
        for method, path, payload in (("GET", "/settings", None), ("POST", "/settings", {}), ("POST", "/test", {"channel": "smtp"})):
            assert http_request(method, HEALTH_PATH + path, key, payload)[0] == 401
            assert http_request("GET", HEALTH_PATH + "/settings", ADMIN_KEY)[0] == 200
        status, cache, raw = http_request("POST", HEALTH_PATH + "/settings", ADMIN_KEY,
                                          {"max_minutes": 45, "alerts": False, "recovery": False})
        assert (status, cache) == (200, "no-store") and json.loads(raw)["max_minutes"] == 45
        before = upstream.chat_count()
        status, _, response = chat(NATIVE_KEY)
        assert status == 503 and b"channel_unavailable" in response and upstream.chat_count() == before
        quota_before = upstream.balance_calls
        upstream.release_stream.set()
        try:
            status, cache, _ = http_request("POST", HEALTH_PATH + "/recheck", ADMIN_KEY, {"account_id": account_id})
            assert status == 202 and cache == "no-store"
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                status, _, raw = http_request("GET", HEALTH_PATH, ADMIN_KEY)
                assert status == 200
                account = next(row for row in json.loads(raw)["accounts"] if row["account_id"] == account_id)
                if account["last_self_check"] and account["status"] != "checking":
                    break
                time.sleep(0.05)
            else:
                raise AssertionError("CPA 管理自检未完成")
            assert account["last_self_check"]["result"] == "passed"
            assert account["last_self_check"]["host_cooldown_reset"] == "cleared"
            assert upstream.balance_calls == quota_before + 1 and upstream.chat_count() == before + 1
            status, _, response = chat(NATIVE_KEY)
            assert status == 200 and b"fixture-ok" in response
        finally:
            upstream.release_stream.clear()
    print("PASS: 渠道健康鉴权、重启保留硬故障、无备选摘除和人工自检恢复", flush=True)


def verify_model_probes(upstream):
    def api(method, path, expected, body=None):
        status, cache, raw = http_request(method, path, ADMIN_KEY, body)
        assert status == expected and cache == "no-store", (method, path, status)
        data = json.loads(raw)
        assert data["schema_version"] == 1
        for secret in (PRIVATE_ERROR_TEXT, "synthetic-private-code", "offline-upstream-fixture", "autoclawcn-test"):
            assert secret.encode() not in raw
        return data

    def wait_batch(batch_id, status):
        deadline = time.monotonic() + 7
        while time.monotonic() < deadline:
            current = api("GET", PROBES_PATH + "?id=" + batch_id, 200)
            if current["status"] == status:
                return current["items"]
            time.sleep(0.05)
        raise AssertionError(f"探测任务未进入 {status}")

    def start(*targets):
        return api("POST", PROBES_PATH, 202, {"targets": list(targets)})["id"]

    def target(row):
        return {field: row[field] for field in ("account_id", "model_id")}

    with running_host():
        before = upstream.chat_count()
        rows = api("GET", AVAILABILITY_PATH, 200)["models"]
        auto = next(row for row in rows if row["model_id"] == "fixture-model")
        other = next(row for row in rows if row["model_id"] == "other-model")
        cline = [row for row in rows if row["model_id"] == CLINE_OFFICIAL]
        assert len(cline) == 2 and auto["result"] == "unknown" and auto["last_probe"] is None
        assert upstream.chat_count() == before
        member_key = management("模型探测成员", "POST", 201, body={"display_name": "probe-fixture"})["api_key"]
        for unauthorized in (None, member_key, NATIVE_KEY):
            for method, path in (("GET", AVAILABILITY_PATH), ("POST", AVAILABILITY_PATH),
                                 ("GET", PROBES_PATH), ("POST", PROBES_PATH), ("POST", PROBES_PATH + "/cancel")):
                status, _, _ = http_request(method, path, unauthorized, {} if method == "POST" else None)
                assert status == 401, (method, path, status)
                api("GET", AVAILABILITY_PATH, 200)
        status, cache, _ = http_request("GET", AVAILABILITY_PATH, ADMIN_KEY, extra_headers={"X-Api-Key": member_key})
        assert status == 403 and cache == "no-store"
        api("POST", PROBES_PATH, 404, {"targets": [{**target(auto), "model_id": "unknown-fixture"}]})
        result = api("POST", AVAILABILITY_PATH, 200, {**target(cline[0]), "mode": "excluded"})["model"]
        assert not result["recommendation_eligible"] and result["result"] == "unknown"

        upstream.hold_headers = True
        try:
            batch = start(target(auto), target(auto), target(other))
            assert upstream.headers_pending.wait(timeout=4)
            progress = api("GET", PROBES_PATH + "?id=" + batch, 200)
            assert [item["status"] for item in progress["items"]] == ["running", "queued"]
            duplicate = api("POST", PROBES_PATH, 409, {"targets": [target(other)]})
            assert duplicate["error"] == "model_probe_busy"
            api("POST", PROBES_PATH + "/cancel", 200, {"id": batch})
            assert upstream.headers_canceled.wait(timeout=4)
            assert [item["status"] for item in wait_batch(batch, "canceled")] == ["canceled", "canceled"]
            assert upstream.chat_count() == before + 1
            upstream.headers_canceled.clear()
            result = wait_batch(start(target(other)), "completed")[0]["evidence"]
            assert result["result"] == "timeout" and result["duration_ms"] >= 1000
            assert upstream.headers_canceled.wait(timeout=4)
            assert wait_batch(start(target(other)), "completed")[0]["reason"] == "probe_backoff"
            assert upstream.chat_count() == before + 2
        finally:
            upstream.hold_headers = False

        # 生成首个有效分片后立即结束，模拟上游尚未发送完成帧。
        upstream.hold_probe_response = True
        try:
            result = wait_batch(start(target(auto)), "completed")[0]["evidence"]
            assert upstream.probe_closed.wait(timeout=4)
        finally:
            upstream.hold_probe_response = False
        assert result["result"] == "available" and result["probed_at"].endswith("Z")
        assert upstream.last_request["stream"] is True and upstream.last_request["max_tokens"] >= 1

        api("POST", AVAILABILITY_PATH, 200, {**target(cline[0]), "mode": "disabled"})
        assert chat(NATIVE_KEY, model=CLINE_MODEL)[0] == 200
        api("POST", AVAILABILITY_PATH, 200, {**target(cline[1]), "mode": "disabled"})
        before = upstream.chat_count()
        assert chat(NATIVE_KEY, model=CLINE_MODEL)[0] == 503 and upstream.chat_count() == before

    with running_host():
        saved = api("GET", AVAILABILITY_PATH, 200)["models"]
        assert next(row for row in saved if row["model_id"] == "fixture-model")["result"] == "available"
        assert all(row["mode"] == "disabled" for row in saved if row["model_id"] == CLINE_OFFICIAL)
        api("POST", AVAILABILITY_PATH, 200, {**target(cline[0]), "mode": "enabled"})
        assert chat(NATIVE_KEY, model=CLINE_MODEL)[0] == 200

        upstream.failure_status = 400
        upstream.failure_code = "model_forbidden"
        try:
            result = wait_batch(start(target(auto)), "completed")[0]["evidence"]
            assert (result["result"], result["upstream_status"], result["upstream_code"]) == (
                "http_400_forbidden", 400, "model_forbidden",
            )
            assert b"request_id=" + result["request_id"].encode() in Path("host.log").read_bytes()
            before = upstream.chat_count()
            assert wait_batch(start(target(auto)), "completed")[0]["reason"] == "health_blocked"
            assert upstream.chat_count() == before
        finally:
            upstream.failure_status = None
            upstream.failure_code = "synthetic-private-code"

        upstream.failure_status = 429
        try:
            result = wait_batch(start(target(cline[0])), "completed")[0]["evidence"]
            assert result["result"] == "rate_limited" and result["upstream_code"] is None
            before = upstream.chat_count()
            assert wait_batch(start(target(cline[0])), "completed")[0]["reason"] == "health_blocked"
            assert upstream.chat_count() == before
            model = next(row for row in api("GET", AVAILABILITY_PATH, 200)["models"] if target(row) == target(cline[0]))
            assert model["mode"] == "enabled" and model["health_status"] == "cooling_down"
            logs = Path("host.log").read_bytes()
            assert PRIVATE_ERROR_TEXT.encode() not in logs and b"synthetic-private-code" not in logs
        finally:
            upstream.failure_status = None
    print("PASS: 模型探测权限、单飞、并发上限、取消、超时、停用恢复、400 熔断与 429 冷却", flush=True)


if __name__ == "__main__":
    with Upstream() as upstream:
        prepare_fixture(upstream.server_port)
        thread = threading.Thread(target=upstream.serve_forever)
        thread.start()
        try:
            verify_members(upstream)
            verify_connect(upstream)
            verify_model_boundary(upstream)
            verify_guidance_ignores_upstream_redirects(upstream)
            account_id = verify_upstream_errors(upstream)
            verify_health_recheck(upstream, account_id)
            verify_model_probes(upstream)
        finally:
            upstream.shutdown()
            thread.join()
    print("PASS CPA 成员宿主回归：管理鉴权、签发与轮换、禁用与撤销、在途 SSE、重启与存储脱敏")
    print("PASS CPA 首次接入：登录、模型交集、越权零上游、五类配置、最小调用示例、错误分类、会话失效")
