# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

das-schnappi 是一个自带控制台的 AI 网关：Go 服务端和 Vue 控制台编进同一个可执行文件。调用方用 OpenAI 兼容的格式访问它
（也认 Anthropic 和 Ollama 自己的写法），它把请求转给上游（目前只有 Ollama），中间按模型名选去处、出错了换目标，
并且只对 OpenAI 写法的对话请求做消息体的结构转换。

- 改 `web/` 之前先读 [web/CLAUDE.md](web/CLAUDE.md)（前端的命令、约定、各个页面的做法都在那里，这里不重复）。
- 细节的出处是两份文档：[项目骨架与构建运行](docs/项目骨架与构建运行.md)（每个接口的约定、配置、需要留意的地方、验证记录）
  和 [AI网关愿景与设计构想](docs/AI网关愿景与设计构想.md)（方向、已经定下的决定、仍待确认的问题）。
- README 是 `docs/README.md`（GitHub 的项目首页认它）。技术文档都放在 `docs/` 下，文件名用中文。

## 常用命令

```bash
make check                   # gofmt 检查 + go vet + go test ./...，提交前跑这个（fmt 只检查不改，要改用 gofmt -w）
go test -race -count=1 ./...                        # 带竞态检测再跑一遍
go test ./internal/server -run 'TestSpeech_StreamBreaks' -v    # 跑一个测试（-run 是正则）

make all                     # 构建前端 + 编译服务端到 bin/schnappi（版本号取 git describe，显示在控制台概览页）
make run                     # 编译并启动，监听 :11435
npm --prefix web run typecheck                      # 只做前端的类型检查
./build.sh                   # 构建 Docker 镜像 das-schnappi:latest 和 das-schnappi:<版本号>，选项见 --help
```

前后端分开起（改前端时）：`go run ./cmd/schnappi` 加 `npm --prefix web run dev`（:5173，把 `/api` 代理到 :11435）。

- 测试不依赖真实的上游和网络：数据库用临时文件，上游用 `httptest` 起假的。新写的测试照着同一个包里现成的测试文件来。
- 页面是编进二进制的（`web/embed.go`）：改了前端要重新 `make all`，只 `go build` 带不上新页面。`web/dist/.gitkeep` 不能删。
- 在仓库根运行网关时，数据库就是 `data/schnappi.db`，那是开发机上的正式配置（账号、密钥、上游）。自动化验证不要用它：
  在临时目录里起网关，或者用 `SCHNAPPI_DB` 指到别处，端口也换一个。
- 验证镜像构建时用单独的镜像名（`sh build.sh --name das-schnappi-verify`），用完删掉，不要占用 `das-schnappi` 这个名字。
- Go 1.24（`go.mod`、Dockerfile 里的 `golang:1.24-alpine`、镜像里 `GOTOOLCHAIN=local`）。`golang.org/x/crypto`、`golang.org/x/term`、
  `modernc.org/sqlite` 现在的版本是最后支持 Go 1.24 的，升级它们之前要先升级 Go 和构建镜像。

## 整体结构

启动顺序（`cmd/schnappi/main.go`）：读启动参数 → 打开 SQLite（顺带升级表结构）→ `settings` 把运行时配置读进内存 → 装配 HTTP 服务。
读不进配置就不启动，不带着一份残缺的配置运行。

| 包 | 管什么 |
| --- | --- |
| `internal/config` | 启动参数：监听地址、日志、数据库文件在哪（`config.yaml` 和 `SCHNAPPI_*` 环境变量） |
| `internal/store` | SQLite 里运行时配置的存取；表结构的版本只往前升 |
| `internal/settings` | 运行时配置的入口：上游、路由、登录账号、调用密钥、转换规则的覆盖 |
| `internal/auth` | 登录账号、会话、登录失败的限次；调用密钥（只存哈希） |
| `internal/upstream` | 上游的类型、`Manager`（按类型找适配器）、各个适配器 |
| `internal/routing` | 路由表：调用方使用的模型名 → 一组目标；按权重抽签、排出故障转移的先后 |
| `internal/transform` | 内置规则、模型家族、转换记录（只存在内存里） |
| `internal/llm` | 中间格式（对话的 `ChatRequest`）、原样转发的请求（`RelayRequest`、`Endpoint`）、给调用方看的错误 |
| `internal/llm/{openai,anthropic,ollama}` | 入口协议：只解码网关要用的字段，把网关的错误写成这种协议的格式 |
| `internal/gateway` | 编排：选去处、过规则、换目标；对外的模型名单（缓存 30 秒）、上游的版本、加载着的模型 |
| `internal/server` | HTTP：路由装配、中间件、管理接口、数据面接口、控制台页面 |

**一个端口上有两类接口，鉴权和严格程度都不一样：**

- 管理接口 `/api/auth/*`、`/api/v1/*`：靠登录 Cookie。请求体是严格的 JSON（不认识的字段会被拒绝，上限 8 KB，路由的写接口 32 KB），
  错误是 `{"error": "说明"}`。
- 数据面接口：`/v1/…` 和 Ollama 写法的 `/api/chat`、`/api/generate`、`/api/embed`、`/api/show`、`/api/tags`、`/api/version`、`/api/ps`，
  靠调用密钥。请求很宽松（只看 `model`、`stream` 和这个接口必有的一样），错误按各自的协议写。
- 两套鉴权都是「一个都没有时就不启用」：没有登录账号时控制台不需要登录（第一个账号要用启动日志里的设置码创建），
  没有调用密钥时数据面不校验调用方。写测试和冒烟脚本时注意这一点。
- Ollama 写法的接口在 `/api/` 下，但属于数据面。`internal/server/apikey.go` 的 `isDataPlane`（靠 `ollamaPaths`）决定一个地址走哪一套：
  新加 `/api/` 下的数据面接口时要登记进去，否则会被当成管理接口（要求登录）或者落到 404。
- 中间件从外到内（`internal/server/server.go` 的 `New`）：访问日志 → panic 恢复 → 拦跨站的写请求（只管管理接口）→
  校验登录（管理接口）→ 校验调用密钥（数据面）→ 路由。

**运行时配置改完立即生效的机制**：`settings.Service` 持有正在用的那几个对象（`*upstream.Manager`、`*routing.Table`、
`*auth.Manager`、`*auth.Keys`、`*transform.Transformer`），`gateway` 和 `server` 拿到的是同一批指针。改配置走 `settings` 的 `change()`：
先写进数据库，再 `reload()` 从库里重读，让各个对象用 `Replace` 换掉里面的内容。新加一种运行时配置时照这条链路做
（`store` 加存取 → `settings` 加变更的方法 → 持有它的对象加 `Replace`），不要绕开它直接改内存。

## 一个数据面请求怎么走

```
入口协议 internal/llm/<协议>    只取 model、stream 和这个接口必有的一样 → llm.RelayRequest（对话是 llm.ChatRequest）
  → gateway.Service.Relay / Chat
      plan      model 命中路由就用路由的目标；否则按模型名找上游（多个上游时取添加先后里第一个有这个模型的，名单缓存 30 秒）
      dispatch  依次试目标。开工之前失败（连不上、任何错误状态码、应答的格式不对、状态码 200 但应答里是错误）就换下一个；
                已经给调用方写出过内容之后不再换
  → 适配器 internal/upstream/ollama*.go   只换 model、带上转换之后的消息，其余照抄原文发给上游；应答读到多少交多少
  → server.respond                      非流式整份写出；流式逐行写出，响应头推迟到有内容可写时；
                                        经路由时把应答里的 model 换回调用方请求的名字；出错按入口协议的格式
```

对话和原样转发的接口各有一段通用的过程（`Chat`、`Relay`），共用 `dispatch` 和 `respond`。**加接口时接到这两段上，不要再复制一份循环。**

流的写法有几种，各在一处说明：适配器用 `streamFormat` 认「上游没有按这种流应答」、收尾和流里的错误
（`data: [DONE]`；带 `event:` 行、以收尾事件结束；一行一个 JSON 对象、以 `done: true` 收尾）；`server` 用 `replyFormat`
决定错误怎么写、流在 HTTP 这一层是什么样子。

## 约定（会改变对外形态的，先对着这几条看）

- **数据面是薄转发**。网关只解释 `model`、`stream`、对话的 `messages`，以及每个接口必有的一样在不在。其余参数原样带给上游，
  应答原样交回，只在经路由时改应答里的 `model`。上游支不支持某个参数由上游说了算：不要在网关里加「认识某个参数 → 校验 → 转换」
  的逻辑，也不要替上游补策略（裁剪、校验维数这类）。想让请求变样的只有转换规则，它只动消息的结构。
- **对外不做透传**。网关只出自己开发的接口：上游有、网关没开发的路径是 404；网关有、上游没有的接口（如 Ollama 上的重排）是 501，
  请求不发出去。要新增或开放一个接口、改变默认行为时，先把边界说清楚再动手。
- **运行时配置都在数据库里**，在控制台里管理，改完立即生效。新功能的配置照这个来，不要往 `config.yaml` 加字段
  （那里只有启动参数）。
- **只有 OpenAI 写法的对话接口过转换规则**。Anthropic 的 `messages`、Ollama 写法的 `messages`、Responses 的 `input` 都是原样交给上游，
  要不要让规则也管它们还没有定（愿景文档「仍待确认」）。
- **错误说明是直接给人看的**：管理接口的 `error` 写明是哪一步失败，前端原样显示；数据面按各自协议的错误格式。
- **转换规则的依据是模型对话模板的原文**。新增或修改内置规则（`internal/transform/rules.go`）和模型家族（`family.go`）之前，
  先读模板原文（Hugging Face 上 `tokenizer_config.json` 里的 `chat_template`），把依据写进规则的说明里。规则的说明文字由服务端下发，
  前端不另抄一份。
- **注释、文档、提交说明用中文**，注释写「为什么这样做」。这是开源项目：代码、测试、文档、提交说明里不要出现密钥、
  内网地址、公司内部系统的名称和人名。
- **提交**直接在 `main` 上做，不开分支，一个功能一个提交。说明是一行中文标题（做了什么，如
  「新增重排接口 POST /v1/rerank：上游没有这个接口时回 501，请求不发出去」）加要点：行为上的变化、验证了什么、没有验证什么。

## 加东西时要去的地方

**一个原样转发的数据面接口**（跨四个包）：

1. `internal/llm/relay.go`：给 `Endpoint` 加常量，在 `Streams()` 里说明是不是流式的。
2. 入口协议包里解析请求：`openai.DecodeRelayRequest` 加一个 `case`（别的写法就新写一个包），只取 `model`、`stream` 和必有的一样。
3. 适配器 `internal/upstream/ollama_openai.go` 的 `relayTargets` 加一行（上游的路径、流的写法）。不登记就等于「上游没有这个接口」，网关回 501。
4. `internal/server`：加处理函数，在 `server.go` 里登记路径，在 `relay.go` 的 `formatFor` 里选应答的写法。
5. 对外列举接口的地方跟上：概览页的运行信息（`web/src/pages/OverviewPage.vue`）、启动时「还没有调用密钥」的警告（`cmd/schnappi/main.go`）、
   README 的接口表、骨架文档第 1、6、9 节。

**一种新类型的上游**：在 `internal/upstream/upstream.go` 加类型常量，新写一个文件实现 `Provider`（探测、列模型），
在 `provider.go` 的 `providers` 里登记；要转发请求再实现 `RelayProvider`（用 `Supports` 说明有哪几个接口）或 `ChatProvider`。
前端在 `UpstreamCard.vue` 的 `TYPE_LABELS` 和 `UpstreamsPage.vue` 的 `TYPES` 里加显示名。细节见骨架文档第 5 节。

**一个管理接口或一项运行时配置**：`store` → `settings`（`change` + `reload`）→ `internal/server` 的处理函数和注册 → 前端的页面，
做法照 `web/CLAUDE.md` 里「改配置的页面」。

## 文档和验证记录跟着代码走

- 改了对外的行为，就同步改 README 的接口表和骨架文档对应的小节（第 6 节按接口分小节，写约定和「怎么调用」）。
- 每做完一块，在骨架文档第 10 节最上面加一条记录（`### 日期：标题`）：做了什么、已验证、没有验证的。
  验证到什么程度照实写，例如只对着假的上游验过、没有拿现成的客户端试过。
- 骨架文档第 9 节「需要留意的地方」记着已知的坑和取舍，改到相关的地方时更新它。往第 10 节里加记录后，
  看一眼文中「最上面一条」这类指法还指不指得对。
