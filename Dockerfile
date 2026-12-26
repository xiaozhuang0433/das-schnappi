# das-schnappi —— AI 网关（Go 服务端 + 控制台前端）
# 三阶段构建：Node 构建前端 → Go 编译（把页面产物编进二进制）→ 打进精简的运行镜像
#
# 构建（在仓库根执行）：
#   ./build.sh                      一键构建，服务器上只需要装 Docker：版本号自动取 git 的标签或提交号（不是 git 仓库时用构建时间），
#                                   镜像打成 das-schnappi:latest 和 das-schnappi:<版本号>。拷贝过去后没有执行权限时用 sh build.sh，
#                                   其余选项（--version、--build-arg 这些）见 ./build.sh --help
#   docker build -t das-schnappi .  不用脚本时的手工写法；下面说的 --build-arg 都是加在这条命令上的
#   （npm 默认 npmmirror 镜像、Go 模块默认 goproxy.cn；内网私有源可覆盖：
#    docker build \
#      --build-arg NPM_REGISTRY=http://nexus.example.com/repository/npm-public/ \
#      --build-arg GOPROXY=https://nexus.example.com/repository/go/ \
#      -t das-schnappi .）
# 运行（把数据卷挂上：配置存在卷里的数据库文件中，不挂的话容器删掉配置就没了）：
#   docker run -d --name schnappi -p 11435:11435 --restart unless-stopped -v schnappi-data:/app/data das-schnappi
#   控制台：http://127.0.0.1:11435 ；存活探测：GET /api/health
#   第一次打开控制台要创建登录账号，需要设置码：docker logs schnappi
#   进不去控制台时（密码忘了、设置码丢了）重置账号，改完要重启容器：
#     docker exec -it schnappi schnappi user set -username admin
#   上游、路由、登录账号、调用密钥、转换规则都在控制台里配置，改完立即生效，不用重启；
#   环境变量可覆盖启动参数：SCHNAPPI_ADDR、SCHNAPPI_LOG_LEVEL、SCHNAPPI_LOG_FORMAT、SCHNAPPI_DB
#   要用配置文件（只有启动参数）时挂载进去并指定路径：
#     docker run -d -p 11435:11435 -v schnappi-data:/app/data -v ./config.yaml:/app/config.yaml:ro das-schnappi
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

# 不用 root 运行：11435 不是特权端口，需要写权限的只有下面这个数据目录
RUN adduser -D -u 10001 schnappi
WORKDIR /app
# 配置（上游、登录账号、调用密钥、转换规则）存在 /app/data 下的一个 SQLite 数据库里，数据库文件里的相对路径
# data/schnappi.db 就落在它下面。先在镜像里建好这个目录并交给 schnappi：
# 第一次挂一个空的命名卷上来时，Docker 沿用这里建好的属主和权限，容器里的程序才写得进去
RUN mkdir -p /app/data && chown schnappi:schnappi /app/data && chmod 700 /app/data
USER schnappi
COPY --from=go-build /out/schnappi /usr/local/bin/schnappi

EXPOSE 11435

# 存活探测：GET /api/health 有应答即视为进程存活。
# 探测地址写死了 11435：用 SCHNAPPI_ADDR 换了监听端口时，要在 docker run 里用 --health-cmd 覆盖（或 --no-healthcheck）
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["wget", "-q", "-O", "/dev/null", "http://127.0.0.1:11435/api/health"]

ENTRYPOINT ["/usr/local/bin/schnappi"]
