#!/usr/bin/env bash
# 在无外网、无端口映射的容器里，用真实 CPA 和合成账号验证路由 HTTP 契约。
set -euo pipefail
cd "$(dirname "$0")/../.."
host=$(docker create --pull never --network none eceasy/cli-proxy-api:v8.1.27)
trap 'docker rm "$host" >/dev/null' EXIT
docker cp "$host:/CLIProxyAPI/CLIProxyAPI" - | docker run --rm -i --pull never --network none \
  --add-host trae-api-cn.mchost.guru:127.0.0.1 \
  -v "$PWD:/src:ro" -v freetier-gocache:/gocache -e GOCACHE=/gocache \
  -w /probe golang:1.26.10 bash -ec '
tar xf -
mkdir plugins auths state
(cd /src && CGO_ENABLED=1 go build -buildvcs=false -buildmode=c-shared -o /probe/plugins/freetier.so .)
cat > config.yaml <<EOF
config-version: 8
server:
  host: "127.0.0.1"
  port: 18317
access:
  api-keys: ["test-only"]
oauth:
  auth-dir: "/probe/auths"
plugins:
  enabled: true
  dir: "/probe/plugins"
  configs:
    freetier:
      enabled: true
      state_dir: "/probe/state"
      enabled_realms: "cn,global"
      auto_checkin: false
      auto_tasks: false
EOF
cat > auths/traecn-test.json <<EOF
{"type":"freetier","vendor":"traecn","realm":"cn","uid":"test","access_token":"offline-fixture"}
EOF
cat > state/state.json <<EOF
{"version":1,"models":[{"vendor_id":"traecn","id":"deepseek-v4.1-flash","realm":"cn","supports_images":false}]}
EOF
./CLIProxyAPI -config /probe/config.yaml >host.log 2>&1 &
cpa=$!
curl -fs --retry 10 --retry-connrefused --retry-delay 1 http://127.0.0.1:18317/healthz >/dev/null
python3 - <<PY
import json, http.client
image = {"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}
tool_image = {"type":"input_image","image_url":"data:image/png;base64,AA=="}
for path, key, payload in [
    ("messages", "type", {"max_tokens":8,"messages":[{"role":"user","content":[image]}]}),
    ("responses", "code", {"input":[{"type":"function_call_output","call_id":"call_test","output":json.dumps([tool_image])}]}),
    ("responses", "code", {"input":[{"type":"function_call_output","call_id":"call_test","output":[{"type":42},tool_image]}]}),
    ("responses", "code", {"input":[{"type":"function_call_output","call_id":"call_test","output":[{"type":"input_file","file_id":42},tool_image]}]}),
]:
    payload["model"] = "traecn-deepseek-v4.1-flash"
    client = http.client.HTTPConnection("127.0.0.1",18317, timeout=10)
    client.request("POST", "/v1/"+path, json.dumps(payload),
                   {"Content-Type":"application/json","Authorization":"Bearer test-only","anthropic-version":"2023-06-01"})
    response = client.getresponse()
    body = json.load(response)
    assert response.status == 400 and body["error"].get(key) == "image_input_unsupported", (path,response.status,body)
    assert body["error"]["message"] == "no available channel supports image input for the requested model", body
    print(path, response.status, body["error"][key])
    client.close()
PY
kill "$cpa"
wait "$cpa" || true
python3 /src/tests/e2e/trae_routing_http.py
'
