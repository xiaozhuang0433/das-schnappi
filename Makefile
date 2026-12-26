# das-schnappi 的构建入口。常用目标：
#   make all     先构建前端，再编译服务端，得到带最新页面的 bin/schnappi
#   make build   只编译服务端（把 web/dist 现有的内容编进去，不重新构建前端）
#   make web     构建前端：类型检查 + 打包到 web/dist
#   make run     编译并启动服务端（默认监听 :11435）
#   make check   格式检查 + go vet + 测试
#   make image   构建 Docker 镜像（前端在里面重新构建），转给 build.sh，和 ./build.sh 的效果一样
#   make clean   删除本地构建产物 bin/

# 版本号写进二进制，显示在控制台概览页：有标签时是标签名，否则是提交号，都没有就是 dev
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
IMAGE   ?= das-schnappi
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build web run check test vet fmt image clean

all: web build

web:
	npm --prefix web run build

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/schnappi ./cmd/schnappi

run: build
	./bin/schnappi

check: fmt vet test

fmt:
	@out="$$(gofmt -l cmd internal web/embed.go)"; \
	if [ -n "$$out" ]; then echo "以下 Go 文件没有格式化（执行 gofmt -w 修复）："; echo "$$out"; exit 1; fi

vet:
	go vet ./...

test:
	go test ./...

image:
	sh build.sh --name $(IMAGE) --version $(VERSION)

clean:
	rm -rf bin
