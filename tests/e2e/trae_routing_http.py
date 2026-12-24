"""以两个独立的本地上游验证 CPA 对 Trae SSE 限流的处理。"""

import http.client
import json
from datetime import datetime, timedelta, timezone
import os
import ssl
import subprocess
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from members_http import (
    ADMIN_KEY, CHAT_PATH, HEALTH_PATH, HOST_PORT, NATIVE_KEY, UPSTREAM_ERRORS_PATH,
    Upstream, http_request, running_host,
)


POOL = "fixture-pool"
HOST = "trae-api-cn.mchost.guru"
ERROR_DETAIL = "synthetic-private-trae-detail"


class TraeHandler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        assert self.headers["X-Ide-Version"] == "3.3.104"
        assert self.headers["X-Ide-Version-Code"] == self.headers["X-App-Version-Code"] == "20260922"
        assert self.headers["X-Ide-Function"] == self.headers["X-App-Function"] == "chat_v3"
        if self.path == "/api/ide/v1/get_detail_param":
            assert body["function"] == "chat_v3"
            catalog = {"config_info_list": [{
                "config_name": "fixture-trae",
                "config_switch": True,
                "model_detail_list": [{"model_name": "fixture-trae__dev"}],
                "display_contact_config": {"consumption_rate": {"data": self.server.billing}},
            }]}
            self.reply("application/json", json.dumps(catalog))
        elif self.path == "/api/ide/v2/llm_raw_chat":
            with self.server.lock:
                self.server.calls += 1
            assert self.headers["User-Agent"] == "Trae/3.3.104" and self.headers["Accept"] == "text/event-stream"
            assert body["stream"] is True and body["raw_chat_function"] == "chat_v3"
            assert (body["config_name"], body["model_name"]) == ("fixture-trae", "fixture-trae__dev")
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            if self.server.business_code is None:
                self.wfile.write(b'event: output\ndata: {"response":"fixture-free"}\n\nevent: done\ndata: {"finish_reason":"stop"}\n\n')
                return
            if self.server.partial:
                self.wfile.write(b'event: output\ndata: {"response":"fixture-partial"}\n\n')
                self.wfile.flush()
                if not self.server.release_error.wait(timeout=10):
                    return
            failure = json.dumps({"code": self.server.business_code, "message": ERROR_DETAIL})
            self.wfile.write(f"event: error\ndata: {failure}\n\n".encode())
        else:
            self.send_error(404)

    def reply(self, content_type, body):
        self.send_response(200)
        self.send_header("Content-Type", content_type)
        self.end_headers()
        self.wfile.write(body.encode())


def start_trae():
    # 证书及域名映射只存在于无外网的测试容器。
    subprocess.run([
        "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
        "-subj", f"/CN={HOST}", "-addext", f"subjectAltName=DNS:{HOST}",
        "-keyout", "mock-tls.key", "-out", "mock-tls.crt",
    ], check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    os.environ["SSL_CERT_FILE"] = str(Path("mock-tls.crt").resolve())
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.load_cert_chain("mock-tls.crt", "mock-tls.key")
    server = ThreadingHTTPServer(("127.0.0.1", 443), TraeHandler)
    server.socket = tls.wrap_socket(server.socket, server_side=True)
    server.lock = threading.Lock()
    server.billing = {"rate": 0}
    server.release_error = threading.Event()
    return server


def prepare_fixture(healthy_port):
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
requests:
  streaming:
    bootstrap-retries: 1
routing:
  retry:
    request-retry: 0
    max-retry-interval: 0
oauth:
  auth-dir: "/probe/auths"
plugins:
  enabled: true
  dir: "/probe/plugins"
  configs:
    freetier:
      enabled: true
      state_dir: "/probe/state"
      cost_priority_routing: true
      auto_checkin: false
      auto_tasks: false
      log_to_host: false
      autoclawcn_base_url: "http://127.0.0.1:{healthy_port}"
""", encoding="utf-8")
    Path("state/state.json").write_text(json.dumps({"version": 1, "model_aliases": {
        "traecn:fixture-trae": POOL,
        "autoclawcn:fixture-model": POOL,
    }}), encoding="utf-8")
    for vendor in ("traecn", "autoclawcn"):
        Path(f"auths/{vendor}-test.json").write_text(json.dumps({
            "type": "freetier", "vendor": vendor, "realm": "cn", "uid": "offline",
            "accessToken": "offline-upstream-fixture", "expiresAt": 9999999999,
        }), encoding="utf-8")


def chat(stream, release_error=None):
    body = {"model": POOL, "stream": stream, "messages": [{"role": "user", "content": "fixture"}]}
    if release_error is None:
        status, _, result = http_request("POST", CHAT_PATH, NATIVE_KEY, body)
        return status, result
    conn = http.client.HTTPConnection("127.0.0.1", HOST_PORT, timeout=10)
    try:
        conn.request("POST", CHAT_PATH, json.dumps(body), {
            "Authorization": "Bearer " + NATIVE_KEY, "Content-Type": "application/json",
        })
        response = conn.getresponse()
        first = response.readline()
        assert b"fixture-partial" in first, "下游未收到 Trae 的首帧"
        release_error.set()
        return response.status, first + response.read()
    finally:
        release_error.set()
        conn.close()


def verify(trae, healthy, stream, partial=False, business_code=4011):
    prepare_fixture(healthy.server_port)
    trae.calls = 0
    trae.partial = partial
    trae.business_code = business_code
    trae.release_error.clear()
    with running_host((POOL,)):
        before = healthy.chat_count()
        status, body = chat(stream, trae.release_error if partial else None)
        assert status == 200 and trae.calls == 1, f"首次调用 HTTP {status}，Trae 调用 {trae.calls} 次"
        assert ERROR_DETAIL.encode() not in body, "下游收到上游错误原文"
        healthy_reply = b"fixture-finish" if stream else b"fixture-ok"
        if partial:
            assert body.count(b"fixture-partial") == 1
            terminal = next(json.loads(line[6:])["error"] for line in body.splitlines()
                            if line.startswith(b'data: {"error":'))
            expected_code, expected_action = {
                4011: ("upstream_rate_limit", "wait_cooldown"),
                1005: ("upstream_hard_credit", "quota_exhausted"),
            }[business_code]
            assert terminal["code"] == expected_code and terminal["action"] == expected_action
            assert "upstream_code" not in terminal and "channel_id" not in terminal
            path = UPSTREAM_ERRORS_PATH + "?request_id=" + terminal["request_id"]
            managed, _, raw = http_request("GET", path, ADMIN_KEY)
            assert managed == 200 and ERROR_DETAIL.encode() not in raw
            records = json.loads(raw)["records"]
            assert len(records) == 1 and records[0]["upstream_status"] == 200
            assert records[0]["upstream_code"] == str(business_code)
            assert records[0]["action"] == expected_action
            assert healthy.chat_count() == before, "已开始的流切换到了健康渠道"
        else:
            assert healthy_reply in body, "首帧前限流未切换渠道"
            assert healthy.chat_count() == before + 1, "健康渠道未成功接管首次请求"
        before = healthy.chat_count()
        status, body = chat(stream)
        assert status == 200 and healthy_reply in body and healthy.chat_count() == before + 1, "冷却期间未选中健康渠道"
        assert trae.calls == 1, "冷却期间再次调用了限流账号"
    print(f"Trae SSE {business_code} 混池回归通过（流式={stream}，首帧后={partial}）")


def verify_half_open(trae, healthy):
    prepare_fixture(healthy.server_port)
    config = Path("config.yaml")
    config.write_text(config.read_text().replace("cost_priority_routing: true", "cost_priority_routing: false"))
    trae.calls = 0
    trae.partial = False
    trae.business_code = 4011
    # 先让 Trae 成为唯一的别名渠道，以验证真实故障写入账号冷却。
    state_path = Path("state/state.json")
    initial = json.loads(state_path.read_bytes())
    auto_path = Path("auths/autoclawcn-test.json")
    auto_saved = auto_path.read_bytes()
    auto_path.unlink()
    with running_host((POOL,)):
        status, _ = chat(False)
        assert status in (429, 503) and trae.calls == 1
        status, _, raw = http_request("GET", HEALTH_PATH, ADMIN_KEY)
        assert status == 200
        account = next(row for row in json.loads(raw)["accounts"] if row["vendor_id"] == "traecn")
        assert account["status"] == "cooling_down" and account["cooldown_stage"] == 1
        assert account["last_error"]["upstream_code"] == "4011"

    # 用以前已到期的持久化时刻触发半开，无需等待真实五分钟。
    auto_path.write_bytes(auto_saved)
    cooled = json.loads(state_path.read_bytes())
    cooled["model_aliases"] = initial["model_aliases"]
    cooled["channel_health"][account["account_id"]]["next_probe_at"] = (
        datetime.now(timezone.utc) - timedelta(seconds=10)).isoformat()
    state_path.write_text(json.dumps(cooled), encoding="utf-8")
    with running_host((POOL,)):
        before = healthy.chat_count()
        status, body = chat(False)
        assert status == 200 and b"fixture-ok" in body and healthy.chat_count() == before + 1
        assert trae.calls == 2, "冷却到期后未放行真实试探"
        status, _, raw = http_request("GET", HEALTH_PATH, ADMIN_KEY)
        assert status == 200
        account = next(row for row in json.loads(raw)["accounts"] if row["vendor_id"] == "traecn")
        assert account["status"] == "cooling_down" and account["cooldown_stage"] == 2
    print("PASS: CPA 混池在冷却到期后放行半开试探并在失败时拉长退避")


FREE_STATUS = "/v0/management/plugins/freetier/models/free-pools"
REFRESH = "/v0/management/plugins/freetier/models/refresh"


class AlertHandler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        self.server.deliveries.append(body)
        self.send_response(500 if self.server.fail else 200)
        self.end_headers()


def verify_free_pool(trae, healthy):
    prepare_fixture(healthy.server_port)
    trae.calls = 0
    trae.business_code = None
    trae.billing = {"rate": 0}
    aliases = (POOL, "fixture-free-secondary")
    with ThreadingHTTPServer(("127.0.0.1", 0), AlertHandler) as alerts:
        alerts.deliveries = []
        alerts.fail = True
        threading.Thread(target=alerts.serve_forever, daemon=True).start()
        with Path("config.yaml").open("a", encoding="utf-8") as config:
            config.write(f"""\
      free_pool_aliases:
        - {POOL}
        - "fixture-free-secondary=traecn:fixture-trae"
      notify_webhook_type: generic
      notify_webhook_url: "http://127.0.0.1:{alerts.server_port}/alerts"
api-keys:
  openai-compatibility:
    - name: "paid-fixture"
      base-url: "http://127.0.0.1:{healthy.server_port}/fixture-native/v1"
      keys:
        - api-key: "offline-native-fixture"
      models:
        - name: "paid-upstream-model"
          alias: "{POOL}"
        - name: "ordinary-upstream-model"
          alias: "ordinary-native-fixture"
""")

        def snapshot():
            status, cache, data = http_request("GET", FREE_STATUS, ADMIN_KEY)
            assert (status, cache) == (200, "no-store")
            document = json.loads(data)
            assert document["schema_version"] == 1
            return document

        def request(model, stream=False):
            return http_request("POST", CHAT_PATH, NATIVE_KEY, {
                "model": model, "stream": stream, "messages": [{"role": "user", "content": "fixture"}],
            })

        def refresh(rate):
            trae.billing = {} if rate is None else {"rate": rate}
            status, _, raw = http_request("POST", REFRESH, ADMIN_KEY)
            assert status == 200, (status, raw)

        def wait_deliveries(count):
            deadline = time.monotonic() + 5
            while len(alerts.deliveries) < count and time.monotonic() < deadline:
                time.sleep(0.02)
            assert len(alerts.deliveries) == count

        def assert_empty():
            before = (trae.calls, healthy.chat_count())
            for alias in aliases:
                for stream in (False, True):
                    status, _, raw = request(alias, stream)
                    assert status == 503 and json.loads(raw)["error"]["code"] == "free_pool_empty", (status, raw)
            assert (trae.calls, healthy.chat_count()) == before

        with running_host(aliases + ("ordinary-native-fixture",)):
            # 原生普通别名可出站。即使模拟原生地址返回 404，也必须实际收到请求。
            before = healthy.chat_count()
            request("ordinary-native-fixture")
            assert healthy.chat_count() == before + 1
            before = healthy.chat_count()
            for alias in aliases:
                status, _, raw = request(alias)
                assert status == 200 and b"fixture-free" in raw, (status, raw)
            assert healthy.chat_count() == before and trae.calls == 2
            assert snapshot()["audit"] == []
            for key in (None, NATIVE_KEY):
                status, _, _ = http_request("GET", FREE_STATUS, key)
                assert status in (401, 403)
                snapshot()
            refresh(0.25)
            assert_empty()
            wait_deliveries(2)
            assert all(alias.encode() in alerts.deliveries[0] for alias in aliases)
            document = snapshot()
            assert [row["reason"] for row in document["audit"]] == ["rate_nonzero"]
            assert all(not pool["members"] for pool in document["pools"])
            assert set(document["audit"][0]["empty_aliases"]) == set(aliases)
            for _ in range(2):
                refresh(0.25)
            wait_deliveries(2)
            status, _, raw = request("traecn-fixture-trae")
            assert status == 200 and b"fixture-free" in raw
            assert healthy.chat_count() == before

        with running_host(aliases):
            assert_empty()
            assert [row["reason"] for row in snapshot()["audit"]] == ["rate_nonzero"]
            wait_deliveries(2)
            alerts.fail = False
            refresh("0×")
            status, _, raw = request(POOL, stream=True)
            assert status == 200 and b"fixture-free" in raw, (status, raw)
            refresh(None)
            assert_empty()
            wait_deliveries(3)
            refresh("低")
            assert_empty()
            wait_deliveries(3)
            assert [row["reason"] for row in snapshot()["audit"]] == [
                "rate_unknown", "rate_restored", "rate_nonzero",
            ]
    print("PASS: CPA 纯免费池明确零倍率、付费和未知摘除、通知重试和去重、重启与恢复")


if __name__ == "__main__":
    with start_trae() as trae, Upstream() as healthy:
        healthy.release_stream.set()
        for server in (trae, healthy):
            threading.Thread(target=server.serve_forever, daemon=True).start()
        verify(trae, healthy, stream=False)
        verify(trae, healthy, stream=True)
        verify(trae, healthy, stream=True, partial=True)
        verify(trae, healthy, stream=False, business_code=4001)
        verify(trae, healthy, stream=False, business_code=1005)
        verify(trae, healthy, stream=True, partial=True, business_code=1005)
        verify_half_open(trae, healthy)
        verify_free_pool(trae, healthy)
