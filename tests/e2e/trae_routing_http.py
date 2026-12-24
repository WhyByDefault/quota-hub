"""以两个独立的本地上游验证 CPA 对 Trae SSE 限流的处理。"""

import http.client
import json
import os
import ssl
import subprocess
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from members_http import (
    ADMIN_KEY, CHAT_PATH, HOST_PORT, NATIVE_KEY, UPSTREAM_ERRORS_PATH,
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
                "display_contact_config": {"consumption_rate": {"data": {"rate": 0}}},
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


if __name__ == "__main__":
    with start_trae() as trae, Upstream() as healthy:
        healthy.release_stream.set()
        for server in (trae, healthy):
            threading.Thread(target=server.serve_forever, daemon=True).start()
        verify(trae, healthy, stream=False)
        verify(trae, healthy, stream=True)
        verify(trae, healthy, stream=True, partial=True)
        verify(trae, healthy, stream=True, partial=True, business_code=1005)
