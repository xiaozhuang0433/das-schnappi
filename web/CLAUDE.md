# web/CLAUDE.md

das-schnappi 控制台前端工程：Vue 3 + TypeScript + Vite + vue-router + Tailwind CSS 3.4 单页应用。构建产物由 Go 服务端编进二进制一起发布，不单独部署。

## 常用命令

```bash
# 在仓库根执行（或 cd web 后去掉 --prefix web）
npm --prefix web install          # 安装依赖（只装到 web/node_modules，不装全局）
npm --prefix web run dev          # 本地热重载（:5173，把 /api 代理到 :8787 的 Go 服务）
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
  数据面接口（OpenAI 兼容的 `/v1/…`）挂在根路径下，按 OpenAI 的格式应答（包括错误的格式），前端不调用它。
- `npm run dev` 默认把请求代理到 `http://127.0.0.1:8787`，Go 服务换了端口时用环境变量 `SCHNAPPI_BACKEND` 覆盖。

## 目录结构

```
src/
├── main.ts                       挂载 Vue 应用与路由
├── App.vue                       顶层 <RouterView />
├── router/index.ts               路由表、占位路由的生成、document.title 同步
├── types/                        接口与通用类型（system.ts / upstream.ts / rules.ts / auth.ts / icon.ts）
├── api/                          HTTP 封装（http.ts）与各接口的请求函数（system.ts / upstream.ts / rules.ts / auth.ts）
├── composables/                  共享状态与通用逻辑（useSession / useClipboard / useBlink）
├── utils/nav.ts                  顶部菜单 TOP_NAV：菜单、路由、占位页的标题与说明的唯一来源
├── utils/format.ts               时间、运行时长、文件大小的格式化
├── styles/index.css              Tailwind 入口、公共组件类（.panel/.btn/.field/.chip…）、过渡类
├── layouts/AppShell.vue          页面外壳：AppHeader + <RouterView>
├── components/
│   ├── AppHeader.vue             公共顶栏：品牌 + 菜单 + 账号菜单（右侧留 #status 插槽）
│   ├── AppIcon.vue               图标集（图标名见 types/icon.ts）
│   ├── UpstreamCard.vue          上游卡片：连通性探测 + 模型列表（窄屏竖排、宽屏表格）
│   ├── ConfirmDialog.vue         公共确认弹窗（替代浏览器原生 confirm）
│   ├── ToastStack.vue            公共轻提示（各页面自己维护 toasts 数组，传进来渲染）
│   ├── RoleList.vue              角色序列：把 "system, user" 显示成一排按角色配色的标签（转换规则页用）
│   └── mascots/                  概览页的几何角色（HomeMascots）
└── pages/
    ├── LoginPage.vue             登录页（/login，不需要登录就能访问）
    ├── OverviewPage.vue          概览（/）：网关运行信息 + 功能模块清单
    ├── UpstreamsPage.vue         上游（/upstreams）：配置里的上游及其状态、模型
    ├── RulesPage.vue             转换规则（/rules）：规则库、模型家族、试一试、最近的转换
    ├── ModulePlaceholderPage.vue 还没有实现的功能模块的占位页（标题与说明取自路由 meta）
    └── NotFoundPage.vue          404 兜底
```

## 登录态、角色与权限（改动前先读）

- 服务端没有配置登录账号时不启用登录：路由照常放行，顶栏不显示账号菜单，概览页顶部提示「没有启用登录」。
- `GET /api/auth/session` 有三种结果：没有启用登录（`enabled: false`）、没登录（401）、已登录（`enabled: true` 加 `username`）。
- **每次切页都会向服务端确认一次登录态**（路由守卫里的 `ensureSession()`，见 `composables/useSession.ts`，不在前端缓存）：
  网关重启后会话就没了，这个人下一次切页就会被送回登录页。不要为了省请求把结果缓存起来；
  **只有服务端回 401 才算没登录**，网络异常时沿用上一次的结果（不因为一次抖动把人踢去登录页）
- 不需要登录的页面，路由写 `meta: { public: true }`（目前只有登录页）。被送到登录页时会带上 `?next=<原地址>`，
  登录页只接受以 `/` 开头且不是 `//` 开头的本站地址
- 登录靠 Cookie，浏览器会自动带上，所以服务端会拒绝两类写请求（防跨站伪造）：`Content-Type` 不是 `application/json` 的，
  以及带着别的站点的 `Origin` 的。**发写请求一律用 `api/http.ts` 的 `jsonBody()`**，不要用表单提交
- 账号和密码都在服务端的配置文件里（`auth.users`）：前端没有修改密码、管理用户的页面，顶栏的账号菜单里只有退出登录

## 调用密钥（对话接口的鉴权，改动前先读）

- 对话接口（`/v1/…`）靠调用密钥鉴权，和上面的控制台登录是两套，互相不能代替。密钥在服务端的配置文件里（`apiKeys`）：
  **前端不生成、不保存、不显示密钥**，也没有管理密钥的页面。
- `GET /api/v1/system/info` 的 `apiKeys` 是配置了的密钥个数，0 表示对话接口没有鉴权。概览页据此在顶部提示「对话接口没有鉴权」，
  并在运行信息里显示「调用密钥：未配置 / 已配置 N 个」。系统信息还没加载到、或者加载失败时不提示，免得闪出一条不属实警告。

## 转换规则页（改动前先读）

- 规则和模型家族的说明文字（标题、做什么、为什么、每一家的要求和依据）都来自服务端的 `GET /api/v1/rules`。
  **前端不要另抄一份**：改规则只改服务端，页面自动跟上。
- 「试一试」调 `POST /api/v1/rules/preview`，请求体只带 `model` 和 `messages`。它不调用上游、不留转换记录；
  规则的命中次数只统计真实的对话请求，所以试一试前后这个数字不变。
- 转换记录只含结构（角色序列和改动说明），**不含消息内容**。不要在前端把对话内容存下来或者拼进记录里。
  记录存在服务端的内存里，最多 200 条，网关重启后清空。
- 这一页是只读的：关闭规则、划定生效范围在服务端配置的 `transform` 里做，页面上没有开关。

## 新增一个功能模块的页面

菜单里标了「尚未实现」的模块（目前只有路由）指向占位页。开始做其中一个时：

1. 写 `src/pages/<模块>Page.vue`，在 `src/api/` 里封装它的请求
2. 在 `src/router/index.ts` 里用它替换对应的占位路由，`meta.nav` 填这个菜单项的 `key`
3. 在 `src/utils/nav.ts` 的 `TOP_NAV` 里去掉该项的 `pending`（占位路由是由带 `pending` 的项自动生成的，去掉后它就不再出现，
   顶栏上的小圆点也会消失，概览页上改标「已实现」）；`description` 留着，概览页的模块清单会显示它
4. 跑 `npm --prefix web run build` 确认严格类型检查与打包通过

## 设计约定

- **样式优先用现成的类**：面板、按钮、表单、标签等在 `styles/index.css` 里（`.panel`、`.btn`、`.btn-primary`、
  `.field`、`.chip`…）；主色等设计变量在 `tailwind.config.cjs`（`brand`、`page`）
- **页面宽度**：内容区统一 `max-w-6xl mx-auto px-4 sm:px-6`，与概览页一致
- **浮层不要放进 `<header>` 里**：顶栏带背景模糊（`backdrop-filter`），fixed 定位的子元素会被它框住
- **顶栏菜单的宽度约定**：≥ md 时菜单与品牌同一行；< md 时菜单挪到品牌下面一行，放不下就换行，不裁切、不横向滚动。
  往顶栏加菜单项时，在 320 / 390 / 768 / 1024 这几个宽度下确认每一项都完整可见
- **路由不要加 `redirect` 形成自环**：vue-router 4 默认 `strict: false`，`path: 'upstreams'` 同时匹配
  `/upstreams` 和 `/upstreams/`
- **凭证红线**：前端代码与构建产物中不得写死任何密钥或内网地址（上游的密钥只经服务端保存和转发）
- **这是开源项目**：代码、注释、提交信息里不要出现公司内部系统的名称、地址和人名
