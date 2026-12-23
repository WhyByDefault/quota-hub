# 构建 quota-hub 的 CLIProxyAPI 动态库插件 freetier.so。
#
# 工具链：CPA v8.1.27 官方镜像实际以 Go 1.26.12 构建，本插件固定使用同属
# Go 1.26 系列的 Debian glibc 镜像 golang:1.26.10 构建；插件与宿主通过 C ABI
# 通信，补丁号差异不影响加载。宿主 CPA 镜像是 Debian(glibc)，Alpine(musl)
# 产出的 .so 会因缺少 libc.musl-*.so 而 dlopen 失败。
FROM golang:1.26.10 AS builder

WORKDIR /src

# 纯 Go 标准库，无第三方依赖（无 go.sum）；关闭 buildvcs 以兼容无 .git 的构建上下文。
ENV CGO_ENABLED=1 \
    GOFLAGS=-buildvcs=false

# 只复制编译必需输入（模块定义、根包入口、内部包、cpasdk 与 go:embed 资源），
# 不复制整个仓库上下文，避免本地凭证或运行数据进入 builder 缓存。
COPY go.mod main.go cgo.go ./
COPY cpasdk ./cpasdk
COPY internal ./internal

# 版本号与 CI 对齐：-trimpath 与可选 -X main.pluginVersion 由构建参数注入
# （scripts/build.sh 目前只传 -s -w）；留空时使用代码内 DefaultVersion。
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
