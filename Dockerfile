# 构建 quota-hub 的 CLIProxyAPI 动态库插件 freetier.so。
#
# 必须使用 Debian glibc 的 golang:1.26.10（与宿主 CPA v8.1.27 的 Go 版本一致）：
# 宿主 CPA 镜像是 Debian(glibc)，Alpine(musl) 产出的 .so 会因缺少
# libc.musl-*.so 而 dlopen 失败。
FROM golang:1.26.10 AS builder

WORKDIR /src

# 纯 Go 标准库，无第三方依赖（无 go.sum）；关闭 buildvcs 以兼容无 .git 的构建上下文。
ENV CGO_ENABLED=1 \
    GOFLAGS=-buildvcs=false

COPY . .

# 版本号与 scripts/build.sh 一致：可由构建参数注入，留空时使用代码内 DefaultVersion。
ARG VERSION=""
RUN set -eux; \
    LDFLAGS="-s -w"; \
    if [ -n "${VERSION}" ]; then \
        LDFLAGS="${LDFLAGS} -X main.pluginVersion=${VERSION}"; \
    fi; \
    go build -buildmode=c-shared -trimpath -ldflags="${LDFLAGS}" -o /out/freetier.so .

# 导出阶段只保留动态库；Compose 的 freetier-plugin 服务把它复制进共享卷，
# 供 CLIProxyAPI 挂载到 /CLIProxyAPI/plugins/freetier.so。
FROM debian:bookworm-slim AS export

COPY --from=builder /out/freetier.so /out/freetier.so

CMD ["sh", "-c", "mkdir -p /plugins && cp /out/freetier.so /plugins/freetier.so"]
