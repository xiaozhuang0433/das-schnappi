# web/CLAUDE.md

das-schnappi 控制台前端工程：Vue 3 + TypeScript + Vite + vue-router + Tailwind CSS 3.4 单页应用。构建产物由 Go 服务端编进二进制一起发布，不单独部署。

## 常用命令

```bash
# 在仓库根执行（或 cd web 后去掉 --prefix web）
npm --prefix web install          # 安装依赖（只装到 web/node_modules，不装全局）
npm --prefix web run dev          # 本地热重载（:5173，把 /api 代理到 :11435 的 Go 服务）
npm --prefix web run typecheck    # 仅做 TypeScript + Vue 模板严格类型检查
npm --prefix web run build        # 类型检查 + 生产构建到 web/dist/
```

## 与服务端的关系（改动前先读）

- **页面是编进 Go 程序的**：`web/embed.go` 用 `go:embed all:dist` 把 `web/dist/` 打进二进制。所以改了前端之后，
  要让 Go 程序带上新页面，必须先 `npm --prefix web run build` 再重新 `go build`；用 `npm run dev` 联调时不需要。
- `web/dist/` 不进仓库，只保留 `web/dist/.gitkeep`（`go:embed` 要求目录里至少有一个文件）。vite 每次构建都会清空
  `dist`，`vite.config.ts` 里的 `keepEmbedPlaceholder` 插件负责把它补回来，不要删。
- 管理接口在 `/api/…`，统一返回 JSON，出错时响应体是 `{ "error": "说明" }`（前端在 `src/api/http.ts` 里解析），
  `error` 里已经写明是哪一步失败，页面上原样显示，不要再加一层「××失败：」的前缀。
  数据面接口挂在根路径下，前端不调用它们：OpenAI 兼容的 `/v1/…`（按 OpenAI 的格式应答，包括错误的格式）、
  Anthropic 写法的 `/v1/messages`、Ollama 写法的 `/api/chat`、`/api/tags` 这几个（在 `/api/` 下，但属于数据面，和这里的 `/api/v1/…` 管理接口是两套）。
- **配置都在控制台里改**：上游、路由、登录账号、调用密钥、转换规则的覆盖存在服务端的数据库里，由这里的页面管理，改完立即生效、不用重启。
  不要把它们加回配置文件（`config.yaml` 里现在只有监听地址、日志、数据库文件的位置），也不要在前端缓存这些配置：每次进页面都向服务端重新取。
- `npm run dev` 默认把请求代理到 `http://127.0.0.1:11435`，Go 服务换了端口时用环境变量 `SCHNAPPI_BACKEND` 覆盖。
  本地第一次启动 Go 服务时，终端里会打印一个设置码，用它创建第一个登录账号。

## 目录结构

```
src/
├── main.ts                       挂载 Vue 应用与路由
├── App.vue                       顶层 <RouterView />
├── router/index.ts               路由表、占位路由的生成、document.title 同步
├── types/                        接口与通用类型（system.ts / upstream.ts / route.ts / rules.ts / auth.ts / apikey.ts / icon.ts / toast.ts）
├── api/                          HTTP 封装（http.ts）与各接口的请求函数
│                                 （system.ts / upstream.ts / route.ts / rules.ts / auth.ts / account.ts / apikey.ts）
├── composables/                  共享状态与通用逻辑（useSession / useToasts / useClipboard / useBlink）
├── utils/
│   ├── nav.ts                    顶部菜单 TOP_NAV：菜单、路由、占位页的标题与说明的唯一来源
│   ├── format.ts                 时间、运行时长、文件大小、比例的格式化
│   ├── error.ts                  把请求的异常变成给人看的说明（errorMessage）
│   ├── credentials.ts            账号名、密码的写法要求（和服务端同一套，提交前先拦一道）
│   ├── list.ts                   文本框和字符串列表之间的互转（一行一项）
│   └── upstream.ts               上游的显示名称（有名称用名称，没有用标识）
├── styles/index.css              Tailwind 入口、公共组件类（.panel/.btn/.field/.chip…）、过渡类
├── layouts/AppShell.vue          页面外壳：AppHeader + <RouterView>
├── components/
│   ├── AppHeader.vue             公共顶栏：品牌 + 菜单 + 账号菜单（没有账号时是「创建登录账号」的入口；右侧留 #status 插槽）
│   ├── AppIcon.vue               图标集（图标名见 types/icon.ts）
│   ├── UpstreamCard.vue          上游卡片：连通性探测 + 模型列表（窄屏竖排、宽屏表格）；修改、删除交给页面处理
│   ├── FormDialog.vue            带表单的弹窗：open 控制显示，字段放在插槽里，提交 / 取消 / 清除出错说明走事件；多列的表单传 wide
│   ├── ConfirmDialog.vue         公共确认弹窗（替代浏览器原生 confirm）
│   ├── ToastStack.vue            公共轻提示（配合 composables/useToasts）
│   ├── RoleList.vue              角色序列：把 "system, user" 显示成一排按角色配色的标签（转换规则页用）
│   ├── RouteTargetList.vue       路由的目标列表：每个目标的上游、模型，连同分到的请求比例（横条）或「备用」标记
│   └── mascots/                  概览页的几何角色（HomeMascots）
└── pages/
    ├── LoginPage.vue             登录页（/login，不需要登录就能访问；网关里还没有账号时转到登录账号页）
    ├── OverviewPage.vue          概览（/）：网关运行信息 + 功能模块清单
    ├── UpstreamsPage.vue         上游（/upstreams）：添加、修改、删除上游，及其状态、模型
    ├── RoutesPage.vue            路由（/routes）：添加、修改、删除路由，查一查一个模型名的去处
    ├── RulesPage.vue             转换规则（/rules）：规则库（可以开关、调整范围）、模型家族、试一试、最近的转换
    ├── APIKeysPage.vue           调用密钥（/keys）：创建、删除；密钥创建后只显示一次
    ├── AccountsPage.vue          登录账号（/accounts）：创建第一个账号、添加、重置密码、删除、改自己的密码
    ├── ModulePlaceholderPage.vue 还没有实现的功能模块的占位页（标题与说明取自路由 meta）
    └── NotFoundPage.vue          404 兜底
```

## 登录态、账号与权限（改动前先读）

- 服务端里一个登录账号都没有时不启用登录：路由照常放行，顶栏右侧显示「创建登录账号」的入口，概览页顶部有提示。
  这时登录账号页顶上是「创建第一个登录账号」的表单，要输入服务端启动日志里的设置码（`POST /api/auth/setup`，在 `useSession().setup`）。
- `GET /api/auth/session` 有三种结果：没有启用登录（`enabled: false`）、没登录（401）、已登录（`enabled: true` 加 `username`）。
- **每次切页都会向服务端确认一次登录态**（路由守卫里的 `ensureSession()`，见 `composables/useSession.ts`，不在前端缓存）：
  网关重启后会话就没了，这个人下一次切页就会被送回登录页。不要为了省请求把结果缓存起来；
  **只有服务端回 401 才算没登录**，网络异常时沿用上一次的结果（不因为一次抖动把人踢去登录页）
- 不需要登录的页面，路由写 `meta: { public: true }`（目前只有登录页）。被送到登录页时会带上 `?next=<原地址>`，
  登录页只接受以 `/` 开头且不是 `//` 开头的本站地址。网关里还没有账号时打开登录页，会被转到登录账号页去创建第一个账号
- 登录靠 Cookie，浏览器会自动带上，所以服务端会拒绝两类写请求（防跨站伪造）：`Content-Type` 不是 `application/json` 的，
  以及带着别的站点的 `Origin` 的。**发写请求一律用 `api/http.ts` 的 `jsonBody()`**，不要用表单提交
- 账号在登录账号页里管理：添加、重置密码、删除、改自己的密码（`src/api/account.ts`；改自己密码的在 `src/api/auth.ts`）。
  **所有登录账号的权限都一样，没有角色之分**：任何一个登录账号都能管理全部配置，包括别的账号。
- 最后一个账号不能删，服务端不允许，页面上按钮也是禁用的。删掉的是当前登录的账号时会话随之失效，页面上主动回到登录页
- 改过密码之后，这个账号在别处的登录会失效；自己改自己的密码时当前会话保留

## 调用密钥（调用模型的接口的鉴权，改动前先读）

- 数据面接口（对话、文本补全、Responses、向量、重排、音频、Anthropic 和 Ollama 写法的几个，`/v1/…` 和 `/api/…` 下）靠调用密钥鉴权，
  和上面的控制台登录是两套，互相不能代替。
- 密钥在调用密钥页里创建、删除。**密钥本身只在创建的那一次响应里出现**：页面把它放在内存里展示一次（连同一段调用示例），
  **不写进 localStorage、sessionStorage 或任何别的地方**，离开页面就没了。列表接口只返回名称和时间，没有密钥，也没有它的哈希。
  不要为了「下次还能看」把密钥存下来：服务端只存哈希、找不回密钥，前提就是它只在创建时出现这一次。
- 调用示例里的地址用 `window.location.origin`（打开控制台的地址就是网关的地址），不要写死任何地址。
- `GET /api/v1/system/info` 的 `apiKeys` 是密钥的个数，0 表示调用模型的接口没有鉴权。概览页据此在顶部提示「调用模型的接口没有鉴权」，
  并在运行信息里显示「调用密钥：未配置 / 已配置 N 个」。系统信息还没加载到、或者加载失败时不提示，免得闪出一条不属实警告。

## 改配置的页面（上游、路由、账号、密钥、转换规则，改动前先读）

这几个页面是同一套做法，加新的配置页时照着来：

- **取值合不合法由服务端判断**。前端只拦不用问服务端就知道的问题（明显的空项、两次密码不一致、账号名的写法，见 `utils/credentials.ts`）；
  其余的把服务端给的说明原样显示在表单下面（`FormDialog` 的 `error`）。用户一改动表单，就把上一次的出错说明收起（监听 `FormDialog` 的 `clear`）。
- **改完立即生效，不用重启**：保存成功后直接用接口返回的那一条更新页面上的列表（例如 `PUT /api/v1/rules/…` 返回这条规则现在的状态），
  或者重新取一次列表；会影响「试一试」的，再跑一次试一试，让人当场看到效果。
- **带表单的弹窗用 `components/FormDialog.vue`**：它一直挂着，用 `open` 控制显示（不要用 `v-if` 包住它，否则进出的过渡播不出来）；
  字段放在默认插槽里，提交、取消通过 `submit`、`cancel` 事件交给页面；保存期间传 `busy`，这时不能重复提交，也不能关掉。
  关闭之后淡出的那一小段时间里它不再响应操作。只需要确认、不要表单的用 `ConfirmDialog`。
- **提示用 `composables/useToasts.ts`**：`const { toasts, toast } = useToasts()`，模板里放 `<ToastStack :toasts="toasts" />`。
  成功的提示说明做了什么（「已保存，立即生效」）；失败的用 `utils/error.ts` 的 `errorMessage(err, '…')` 原样传入，类型是 `'error'`。
- **删除先确认**，确认框里写明后果（如「之后用它发来的请求会立即被拒绝」）。列表里的删除按钮用 `.btn-ghost-danger`，平时不抢眼。
- 服务端的 JSON 请求体上限是 8 KB（路由的写接口是 32 KB），带了不认识的字段会被拒绝。
- 上游类型的选项在 `pages/UpstreamsPage.vue` 的 `TYPES`，显示名在 `components/UpstreamCard.vue` 的 `TYPE_LABELS`：服务端接了新类型的上游时两处都要加。

## 转换规则页（改动前先读）

- 规则和模型家族的说明文字（标题、做什么、为什么、每一家的要求和依据）都来自服务端的 `GET /api/v1/rules`。
  **前端不要另抄一份**：改规则只改服务端，页面自动跟上。
- 页面上能改的只有三类：开关一条规则、调整一条规则追加 / 排除的模型（`PUT /api/v1/rules/{id}`，请求体带上它现在的追加和排除，
  是一次完整的覆盖，不是只改一项）、把模型归到某个家族名下（`PUT /api/v1/rules/families/{id}`）。都清空等于恢复默认。
  **规则本身（做什么、对哪些家族生效）是内置的**：前端不要另写一份，也不要提供「新建规则」的入口。
- 「试一试」调 `POST /api/v1/rules/preview`，请求体只带 `model` 和 `messages`。它不调用上游、不留转换记录；
  规则的命中次数只统计真实的对话请求，所以试一试前后这个数字不变。
  消息里可以有模型发起的工具调用和工具结果（role 为 `tool`）：结果里带工具调用的列出工具名和参数，工具结果前标出是哪个工具的
  （`PreviewMessage` 的 `tool_calls`、`tool_name`）。结构转换不动它们，只是原样列出。
- 转换记录只含结构（角色序列和改动说明），**不含消息内容**。不要在前端把对话内容存下来或者拼进记录里。
  记录存在服务端的内存里，最多 200 条，网关重启后清空。

## 路由页（改动前先读）

- 一条路由是「调用方使用的模型名 → 一组目标」，每个目标是某个上游上的某个模型，带一个权重。接口在 `src/api/route.ts`，
  类型在 `src/types/route.ts`。名字是路由的标识，创建之后不能改；修改是整组目标一起换（`PUT /api/v1/routes/{name}`）。
- **选哪个目标、失败之后怎么换，都在服务端**（`internal/routing`、`internal/gateway`）：有权重的目标按权重抽签，
  权重为 0 的只做备用；排在前面的目标在开工之前出错就换下一个，已经给调用方写出过内容之后不换。前端只负责把比例显示出来
  （`RouteTargetList.vue` 里的横条），**不要在前端另写一份挑选或者故障转移的逻辑**。
- 没有命中任何路由的模型名照旧直接找上游，路由是追加上去的，不是必经的一步。「查一查」（`GET /api/v1/routes/lookup?model=…`）
  会把三种情况都返回——命中路由、直接找上游、哪里都去不了（原因在 `error` 里）；查不到不算请求失败，照样是 200。
- 路由名里可以带斜杠（像 `Qwen/Qwen3-8B`），请求地址里用 `encodeURIComponent` 整个编码。
- 还有路由指向的上游不能删（服务端回 409），页面上不做额外的拦截，把服务端的说明原样提示出来。
- 提交时没写权重的目标服务端按 1 算；页面上的新目标默认权重 1。

## 新增一个功能模块的页面

目前菜单里的模块都已实现，没有占位页。以后再有「尚未实现」的模块时，在 `TOP_NAV` 里给它标 `pending`，它就指向占位页。开始做其中一个时：

1. 写 `src/pages/<模块>Page.vue`，在 `src/api/` 里封装它的请求
2. 在 `src/router/index.ts` 里用它替换对应的占位路由，`meta.nav` 填这个菜单项的 `key`
3. 在 `src/utils/nav.ts` 的 `TOP_NAV` 里去掉该项的 `pending`（占位路由是由带 `pending` 的项自动生成的，去掉后它就不再出现，
   顶栏上的小圆点也会消失，概览页上改标「已实现」）；`description` 留着，概览页的模块清单会显示它
4. 跑 `npm --prefix web run build` 确认严格类型检查与打包通过

## 设计约定

- **样式优先用现成的类**：面板、按钮、表单、标签等在 `styles/index.css` 里（`.panel`、`.btn`、`.btn-primary`、`.btn-ghost-danger`、
  `.field`、`.chip`…）；主色等设计变量在 `tailwind.config.cjs`（`brand`、`page`）
- **页面宽度**：内容区统一 `max-w-6xl mx-auto px-4 sm:px-6`，与概览页一致
- **浮层不要放进 `<header>` 里**：顶栏带背景模糊（`backdrop-filter`），fixed 定位的子元素会被它框住
- **顶栏菜单的宽度约定**：≥ lg（1024px）时菜单与品牌同一行；< lg 时菜单挪到品牌下面一行，放不下就换行，不裁切、不横向滚动。
  往顶栏加菜单项时，在 320 / 390 / 768 / 1024 这几个宽度下确认每一项都完整可见
- **路由不要加 `redirect` 形成自环**：vue-router 4 默认 `strict: false`，`path: 'upstreams'` 同时匹配
  `/upstreams` 和 `/upstreams/`
- **凭证红线**：前端代码与构建产物中不得写死任何密钥或内网地址（上游的密钥只经服务端保存和转发）
- **这是开源项目**：代码、注释、提交信息里不要出现公司内部系统的名称、地址和人名
