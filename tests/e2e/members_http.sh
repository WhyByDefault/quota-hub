#!/usr/bin/env bash
# 复用 routing_http.sh 的隔离模式。镜像由门禁预先准备，测试运行期间只允许容器内回环通信。
set -euo pipefail
cd "$(dirname "$0")/../.."
host=$(docker create --pull never --network none eceasy/cli-proxy-api:v8.1.27)
trap 'docker rm "$host" >/dev/null' EXIT
docker cp "$host:/CLIProxyAPI/CLIProxyAPI" - | docker run --rm -i --pull never --network none \
  -v "$PWD:/src:ro" -v freetier-gocache:/gocache -e GOCACHE=/gocache \
  -e GOTOOLCHAIN=local -e CGO_ENABLED=1 -w /probe golang:1.26.10 bash -ec '
tar xf -
mkdir plugins auths state
(cd /src && go build -buildvcs=false -buildmode=c-shared -o /probe/plugins/freetier.so .)
python3 /src/tests/e2e/members_http.py
'
