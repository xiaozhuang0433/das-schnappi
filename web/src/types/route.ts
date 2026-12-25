/** 路由的一个目标（接口的响应里）：某个上游上的某个模型，连同它分到多少请求 */
export interface RouteTarget {
  /** 上游的标识 */
  upstream: string;
  /** 在上游那边使用的模型名；为空表示和路由同名 */
  model: string;
  /** 权重：有权重的目标按权重分担请求，为 0 的只做备用 */
  weight: number;
  /** 被第一个选中的比例（0 到 1）：只在有权重的目标之间分，备用的是 0 */
  share: number;
}

/** 一条路由：调用方用 name 请求，网关把它交给 targets 中的一个 */
export interface Route {
  name: string;
  targets: RouteTarget[];
  /** ISO 8601 格式 */
  createdAt: string;
  updatedAt: string;
}

/** 添加、修改路由时提交的目标。权重不写时服务端按 1 算 */
export interface RouteTargetInput {
  upstream: string;
  model: string;
  weight: number;
}

/** POST /api/v1/routes 的请求体 */
export interface RouteInput {
  name: string;
  targets: RouteTargetInput[];
}

/** GET /api/v1/routes/lookup?model=… 的响应：一个模型名的去处 */
export interface RouteLookup {
  model: string;
  /** route（命中了路由）或者 upstream（按模型名直接找到了上游）；哪里都去不了时没有这个字段 */
  via?: 'route' | 'upstream';
  /** 命中的路由；没有命中时没有这个字段 */
  route?: { name: string; targets: RouteTarget[] };
  /** 直接找上游时会交给哪个上游 */
  upstream?: string;
  /** 为什么哪里都去不了（没有上游、找不到模型）；能去时没有这个字段 */
  error?: string;
}
