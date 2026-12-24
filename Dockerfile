# das-schnappi —— AI 网关（Go 服务端 + 控制台前端）
# 三阶段构建：Node 构建前端 → Go 编译（把页面产物编进二进制）→ 打进精简的运行镜像
#
# 构建（在仓库根执行）：
#   docker build -t das-schnappi .
#   （npm 默认 npmmirror 镜像、Go 模块默认 goproxy.cn；内网私有源可覆盖：
#    docker build \
#      --build-arg NPM_REGISTRY=http://nexus.example.com/repository/npm-public/ \
#      --build-arg GOPROXY=https://nexus.example.com/repository/go/ \
#      -t das-schnappi .）
# 运行：
#   docker run -d --name schnappi -p 8787:8787 --restart unless-stopped das-schnappi
#   控制台：http://127.0.0.1:8787 ；存活探测：GET /api/health
#   环境变量可覆盖配置：SCHNAPPI_ADDR、SCHNAPPI_LOG_LEVEL、SCHNAPPI_LOG_FORMAT
#   要用配置文件时挂载进去并指定路径：
#     docker run -d -p 8787:8787 -v ./config.yaml:/app/config.yaml:ro das-schnappi
#
# 基础镜像默认走 DaoCloud 镜像站（Docker Hub 直连在国内网络经常拉不动；它的镜像摘要与 Docker Hub 官方一致），
# 网络环境变化时用 --build-arg 覆盖下面三个镜像。换源之前先核对摘要，两者应当相同：
#   docker buildx imagetools inspect <镜像站>/library/golang:1.24-alpine
#   docker buildx imagetools inspect docker.io/library/golang:1.24-alpine
# 首次构建要下载 Node 和 Go 两个构建镜像（约 130MB），网络慢时大部分时间花在这里，不是构建卡住了。
ARG NODE_IMAGE=docker.m.daocloud.io/library/node:22-alpine
ARG GO_IMAGE=docker.m.daocloud.io/library/golang:1.24-alpine
ARG BASE_IMAGE=docker.m.daocloud.io/library/alpine:3.21

# ---- 阶段一：构建控制台（Vue 3 + TypeScript + Vite）----
FROM ${NODE_IMAGE} AS web-build

ARG NPM_REGISTRY=https://registry.npmmirror.com

WORKDIR /web
# 依赖清单单独成层：只改业务代码时不重装 node_modules
COPY web/package.json web/package-lock.json ./
RUN npm ci --registry="${NPM_REGISTRY}"
# dist 已由 .dockerignore 排除，不会把本地的旧产物带进来
COPY web/ ./
RUN npm run build

# ---- 阶段二：编译服务端（阶段一的页面产物一并编进二进制）----
FROM ${GO_IMAGE} AS go-build

ARG GOPROXY=https://goproxy.cn,direct
ARG VERSION=dev
# GOTOOLCHAIN=local：镜像里的 Go 版本不满足 go.mod 时直接报错，不悄悄下载别的工具链
ENV CGO_ENABLED=0 \
    GOPROXY=${GOPROXY} \
    GOTOOLCHAIN=local

WORKDIR /src
# 依赖单独成层：go.mod / go.sum 没变时不重新下载
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY web/embed.go web/embed.go
COPY --from=web-build /web/dist/ web/dist/
RUN go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/schnappi ./cmd/schnappi

# ---- 阶段三：运行镜像（只有一个静态编译的可执行文件，不含 Node / Go 工具链）----
FROM ${BASE_IMAGE}

# 之后要调用走 HTTPS 的云端 AI 服务，需要根证书。
# 直接从编译阶段拷贝，这一步不联网（alpine 镜像自带 wget，存活探测用它）
COPY --from=go-build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt

# 不用 root 运行：8787 不是特权端口，目前也没有需要写权限的目录
RUN adduser -D -u 10001 schnappi
USER schnappi
WORKDIR /app
COPY --from=go-build /out/schnappi /usr/local/bin/schnappi

EXPOSE 8787

# 存活探测：GET /api/health 有应答即视为进程存活。
# 探测地址写死了 8787：用 SCHNAPPI_ADDR 换了监听端口时，要在 docker run 里用 --health-cmd 覆盖（或 --no-healthcheck）
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["wget", "-q", "-O", "/dev/null", "http://127.0.0.1:8787/api/health"]

ENTRYPOINT ["/usr/local/bin/schnappi"]
