# das-schnappi

一个自带控制台的 AI 网关。调用方用 OpenAI 兼容的接口访问它，它把请求转给上游的 AI 服务（目前支持 Ollama），
中间按模型名选去处、出错了换一个，并整理对话请求里消息的结构。
也认 Anthropic 的对话格式（给 Claude Code 这类工具用）和 Ollama 自己的格式（给 Open WebUI 这类只会说 Ollama 格式的客户端用）：
它们把地址指到网关就行。这几类现成的客户端还没有拿实物试过，见「现状」。

整个网关是一个可执行文件，控制台页面也编在里面；也可以打成 Docker 镜像。上游、路由、账号、密钥这些配置都在控制台里改，
改完立即生效，不用重启。

## 它做什么

- **统一的入口**：调用方只面对网关，按 OpenAI 的格式调用（也认 Anthropic 和 Ollama 自己的格式）。给模型起一个固定的名字指到不同的上游模型上，换模型、换上游时客户端不用改。
- **模型路由**：一个模型名可以指到一组「上游上的模型」。多个目标按权重分担请求，权重为 0 的做备用；
  排在前面的目标在开始应答之前出了错，就换下一个。
- **消息结构转换**：对话请求发给上游之前，按一组内置规则整理消息的结构，比如把 system 消息放到最前面、合并相邻的同角色消息。
  每条规则有自己的生效范围（全部模型，或者某几个模型家族），可以关掉，也可以调整它对哪些模型生效。
  控制台里能拿一个请求试一试，也能看到最近的请求命中了哪些规则、改了什么。
- **不替上游把关**：除了模型名、要不要流式、对话的消息结构，网关不解释请求里的其它参数，原样交给上游；上游的应答也原样交回。
  一个参数支不支持，由上游决定。上游没有的接口（比如 Ollama 上的重排），网关上对应的接口回 501。
- **鉴权**：控制台用登录账号，调用模型的接口用调用密钥，两套互相独立。
- **部署简单**：静态编译的单个可执行文件，不需要 cgo；要保存的只有配置所在的一个 SQLite 文件。

## 接口

OpenAI 写法的，按 OpenAI 的格式应答，流式时是对应的流式写法：

| 接口 | 作用 |
| --- | --- |
| `POST /v1/chat/completions` | 对话，可以流式。对话的消息会经过结构转换 |
| `POST /v1/completions` | 文本补全：给一段提示，模型接着往下写。可以流式 |
| `POST /v1/responses` | Responses，可以流式 |
| `POST /v1/embeddings` | 把文本转成向量（embedding），可以一次传一批 |
| `POST /v1/rerank` | 重排：给一批文档按和一个问题的相关程度排序。上游没有这个接口时回 501（Ollama 就没有） |
| `POST /v1/audio/speech` | 语音合成：给一段文字，交回音频 |
| `POST /v1/audio/transcriptions` | 语音转文字：上传一个音频文件 |
| `POST /v1/audio/translations` | 语音翻译：上传一个音频文件，交回译成英文的文字 |
| `GET /v1/models` | 网关对外提供的全部模型 |
| `GET /v1/models/{model}` | 一个模型的详情 |

另外两种写法的，鉴权、路由、出错时换目标都一样：

| 接口 | 写法 | 作用 |
| --- | --- | --- |
| `POST /v1/messages` | Anthropic | 对话，可以流式。应答和错误都按 Anthropic 的格式 |
| `POST /api/chat`、`POST /api/generate` | Ollama | 对话、生成。不写 `stream` 就是流式（Ollama 的默认值） |
| `POST /api/embed`、`POST /api/show` | Ollama | 向量、模型详情 |
| `GET /api/tags`、`GET /api/version`、`GET /api/ps` | Ollama | 模型列表、版本、此刻加载着的模型 |

Ollama 写法里只开了这几个：管理模型的接口（拉模型、删模型这些）没有开放，照旧是 404。

## 快速开始

### 用 Docker

```bash
git clone https://github.com/xiaozhuang0433/das-schnappi.git
cd das-schnappi
./build.sh                    # 服务器上只需要 Docker；拷贝过去后没有执行权限时用 sh build.sh

# 配置存在数据卷里的一个 SQLite 文件中。不挂数据卷的话，容器一删配置就没了
docker run -d --name schnappi -p 11435:11435 --restart unless-stopped -v schnappi-data:/app/data das-schnappi
```

`./build.sh` 构建出 `das-schnappi:latest` 和 `das-schnappi:<版本号>`。版本号取 git 的标签或提交号，写进程序、显示在控制台的概览页；
直接拷贝代码目录（不是 git 仓库）时用构建的时间，`./build.sh --version v1.0.0` 可以自己指定。
手工构建的写法是 `docker build -t das-schnappi .`。

构建时基础镜像默认从 DaoCloud 镜像站拉取，国内网络也能构建。想换成别的（比如 Docker Hub），加 `--build-arg` 覆盖
（脚本不认识的参数原样转给 `docker build`），写法见[项目骨架与构建运行](项目骨架与构建运行.md)第 7 节。

### 从源码构建

需要 Go 1.24 和 Node.js 22 或更新的版本。

```bash
git clone https://github.com/xiaozhuang0433/das-schnappi.git
cd das-schnappi
npm --prefix web install    # 装前端用到的依赖，第一次需要
make all                    # 构建控制台 + 编译服务端，产物是 bin/schnappi
make run                    # 启动，监听 :11435
```

第一次构建要下载 Go 模块和 npm 包。网络不顺时换成国内的源：`GOPROXY=https://goproxy.cn,direct make all`，
装依赖时用 `npm --prefix web install --registry=https://registry.npmmirror.com`（构建镜像时默认用的就是这两个）。

## 第一次使用

1. 打开控制台 <http://127.0.0.1:11435>，用启动日志里的**设置码**创建第一个登录账号（日志里搜 `setupCode`；
   用 Docker 的话是 `docker logs schnappi`）。创建之后控制台就要登录了。
2. 在「上游」页添加上游。目前支持 Ollama，地址填它的根地址（如 `http://127.0.0.1:11434`），结尾不要带 `/api`。
   网关跑在容器里时，宿主机上的 Ollama 要写 `http://host.docker.internal:11434`。
3. 需要的话，在「路由」页给模型起别名，或者把一个模型名指到多个目标上。这一步可以跳过：
   没有路由时，`model` 写的就是上游那边的模型名。
4. 在「调用密钥」页创建一个密钥。密钥只显示这一次，要当场保存。
5. 调用：

   ```bash
   curl http://127.0.0.1:11435/v1/chat/completions \
     -H 'Authorization: Bearer sk-...' \
     -H 'Content-Type: application/json' \
     -d '{"model":"qwen2.5:7b","messages":[{"role":"user","content":"你好"}]}'
   ```

   请求体里加 `"stream":true` 就是流式。用 OpenAI 的 SDK 时，把 base URL 指到 `http://127.0.0.1:11435/v1`，API key 填调用密钥。
   `GET /v1/models` 列出全部可用的模型名。

   用 Ollama 的客户端（比如 Open WebUI）时，把 Ollama 的地址换成 `http://127.0.0.1:11435`，密钥填调用密钥。
   用 Anthropic 的 SDK（或 Claude Code 这类工具）时，base URL 指到 `http://127.0.0.1:11435`。

## 配置

分两层：

- **启动参数**（监听地址、日志、数据库文件在哪）读 `config.yaml` 和环境变量，改完要重启。
  没有配置文件时全部用默认值，示例见 [config.example.yaml](../config.example.yaml)。
- **运行时配置**（上游、路由、登录账号、调用密钥、转换规则的覆盖）存在一个 SQLite 文件里，在控制台里改，**改完立即生效**。

默认监听 `:11435`，数据库文件是 `data/schnappi.db`。备份、迁移配置就是拷走这一个文件。

## 需要知道的

- **行为跟着上游走。** 网关只解释模型名、要不要流式和对话的消息结构，其余参数原样交给上游，应答原样交回。
  工具调用、图片、模型思考这些支不支持，取决于上游；上游不认识的参数，网关也不拦。
  音频的三个接口要在 Ollama 上有支持音频的模型才用得上。
- **对外只有上面列的这些接口，网关不做透传。** 上游有、网关没有开发的接口（比如 Ollama 上管理模型的 `/api/pull`）是 404；
  网关有、上游没有的接口（比如 Ollama 上的重排）是 501。
- **只有 OpenAI 写法的对话接口做消息结构转换。** Anthropic 写法的对话、Ollama 写法的对话、Responses 的 `input` 现在原样交给上游，
  不经过转换规则。
- **先把账号和密钥建好。** 没有登录账号时控制台不需要登录，没有调用密钥时调用模型的接口不校验调用方，
  任何能访问到端口的人都能用。第一次启动后先把它们建好，在那之前不要把端口暴露到不可信的网络。
- **不返回 CORS 响应头。** 网页里用 JavaScript 跨域直接调会被浏览器拦下，请从服务端调用。

## 文档

- [AI网关愿景与设计构想](AI网关愿景与设计构想.md)：要解决的问题、整体架构、转换规则的设计、已经定下的决定和路线图。
- [项目骨架与构建运行](项目骨架与构建运行.md)：每个接口的用法和约定、配置的细节、需要留意的地方、验证记录。

## 开发

```bash
make check                      # 格式检查 + go vet + 测试
make all && make run            # 构建控制台 + 编译服务端，然后启动
```

改前端时前后端分开起：

```bash
go run ./cmd/schnappi           # 服务端，监听 :11435
npm --prefix web install        # 第一次需要
npm --prefix web run dev        # 前端热重载 :5173，/api 代理到 :11435
```

## 现状

个人项目，开发中。目前只对接了 Ollama 一种上游，实测过的是 Ollama 0.40.23。调用都是用 curl 和自己写的脚本发的，
还没有拿 OpenAI 的 SDK 或现成的客户端（Open WebUI 这些）试过。音频接口的请求在真实的 Ollama 上都被拒绝了
（那台 Ollama 上没有支持音频的模型），成功的应答只对着假的上游验过。后面的计划见愿景文档的「演进路线」。

有问题或建议，欢迎提 Issue。

## 许可证

本项目采用 [MIT 许可证](../LICENSE)。
