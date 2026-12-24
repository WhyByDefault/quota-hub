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
CHAT_PATH = "/v1/chat/completions"
UPSTREAM_PREFIX = "/autoclaw-proxy/proxy/"
MODEL = "autoclawcn-fixture-model"
HOST_PORT = 18317


class Upstream(ThreadingHTTPServer):
    def __init__(self):
        super().__init__(("127.0.0.1", 0), UpstreamHandler)
        self.calls = 0
        self.lock = threading.Lock()
        self.stream_started = threading.Event()
        self.release_stream = threading.Event()

    def chat_count(self):
        with self.lock:
            return self.calls


class UpstreamHandler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def send_json(self, payload):
        raw = json.dumps(payload).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        if self.path != UPSTREAM_PREFIX + "autoclaw-model-config":
            self.send_error(404)
            return
        self.send_json({"models": [{
            "id": "fixture-model", "name": "Fixture", "contextWindow": 8192,
            "maxTokens": 1024, "input": ["text"],
        }]})

    def do_POST(self):
        # 每次 POST 都计数，即使负向场景意外打到错误的上游路径。
        with self.server.lock:
            self.server.calls += 1
        if self.path != UPSTREAM_PREFIX + "autoclaw/v1/chat/completions":
            self.send_error(404)
            return
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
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


def prepare_fixture(upstream_port):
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
      enabled_realms: "cn"
      members_enabled: true
      image_aware_routing: false
      cost_priority_routing: false
      auto_checkin: false
      auto_tasks: false
      auto_raccoon_daily_grant: false
      log_to_host: false
      autoclawcn_base_url: "http://127.0.0.1:{upstream_port}"
""", encoding="utf-8")
    Path("auths/autoclawcn-test.json").write_text(json.dumps({
        "type": "freetier", "vendor": "autoclawcn", "realm": "cn",
        "uid": "test", "accessToken": "offline-upstream-fixture", "expiresAt": 9999999999,
    }), encoding="utf-8")


@contextmanager
def running_host():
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
                if status == 200 and any(row["id"] == MODEL for row in json.loads(body)["data"]):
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


def http_request(method, path, key=None, body=None, timeout=10):
    headers = {}
    if body is not None:
        headers["Content-Type"] = "application/json"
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


def chat(key, stream=False):
    return http_request("POST", CHAT_PATH, key, {
        "model": MODEL,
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


if __name__ == "__main__":
    with Upstream() as upstream:
        prepare_fixture(upstream.server_port)
        thread = threading.Thread(target=upstream.serve_forever)
        thread.start()
        try:
            verify_members(upstream)
        finally:
            upstream.shutdown()
            thread.join()
    print("PASS CPA 成员宿主回归：管理鉴权、签发与轮换、禁用与撤销、在途 SSE、重启与存储脱敏")
