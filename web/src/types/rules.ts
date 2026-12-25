/** PUT /api/v1/rules/{ruleId} 的请求体：对一条内置规则的覆盖。三项都和默认一样时等于恢复默认 */
export interface RuleOverride {
  /** 关闭这条规则 */
  disabled: boolean;
  /** 规则原本的范围之外，这些模型也应用这条规则 */
  models: string[];
  /** 这些模型不应用这条规则，优先于 models */
  except: string[];
}

/** 一条结构转换规则（GET /api/v1/rules） */
export interface TransformRule {
  /** 规则标识 */
  id: string;
  /** 给人看的简称 */
  title: string;
  /** 规则做什么 */
  description: string;
  /** 为什么需要它：哪些模型会出什么问题 */
  why: string;
  /** 只对这些模型家族生效；空数组表示对全部模型生效 */
  families: string[];
  /** false 表示这条规则被关闭了 */
  enabled: boolean;
  /** 在控制台里改写过这条规则（和内置的默认范围不一样） */
  configured: boolean;
  /** 追加的模型：规则原本的范围之外，这些模型也应用这条规则 */
  models: string[];
  /** 排除的模型，优先于 models */
  except: string[];
  /** 启动以来这条规则实际改动过的请求数（不含「试一试」） */
  hits: number;
}

/** 一个模型家族：对话模板的要求相同的一类模型 */
export interface ModelFamily {
  id: string;
  title: string;
  /** 几个能被认出来的模型名 */
  examples: string[];
  /** 依据：对照了哪些模型的对话模板 */
  source: string;
  /** 这些对话模板对消息结构的要求 */
  note: string;
  /** 在控制台里归到这个家族名下的模型（不算从模型名认出来的那些） */
  custom: string[];
  /** 这个家族的模型会应用的规则，按应用的先后排列 */
  rules: string[];
}

/** GET /api/v1/rules 的响应 */
export interface TransformRules {
  rules: TransformRule[];
  families: ModelFamily[];
}

/** 一条规则做的一处改动 */
export interface TransformChange {
  /** 规则标识 */
  rule: string;
  /** 人能看懂的说明 */
  detail: string;
}

/** POST /api/v1/rules/preview 的响应：一个请求发出去之前会被怎么转换 */
export interface TransformPreview {
  /** 转换时依据的模型名 */
  model: string;
  /** 模型被认成的家族；认不出时是空串 */
  family: string;
  /** 这个请求会交给哪个上游；选不出上游时没有这个字段 */
  upstream?: string;
  /** 命中的路由名；没有命中路由时没有这个字段 */
  route?: string;
  /** 命中的路由一共有几个目标。试一试只按排在第一位的那个目标转换 */
  routeTargets?: number;
  /** 结构转换前、后的角色序列，如 "user, system, user" */
  before: string;
  after: string;
  /** 转换之后的消息 */
  messages: PreviewMessage[];
  changes: TransformChange[];
}

/** 试一试的结果里的一条消息 */
export interface PreviewMessage {
  role: string;
  content: string;
  /** 模型在这一轮发起的工具调用，只有 assistant 消息有 */
  tool_calls?: PreviewToolCall[];
  /** 被执行的工具名，只有工具结果（role 为 tool）有 */
  tool_name?: string;
}

/** 试一试的结果里的一次工具调用（没有 id：它只用来把工具结果和调用对应上，和结构转换无关） */
export interface PreviewToolCall {
  name: string;
  /** 参数，一个 JSON 对象的文本 */
  arguments: string;
}

/** 一条转换记录（只记结构，不记消息内容） */
export interface TransformRecord {
  /** ISO 8601 格式 */
  time: string;
  /** 和访问日志、X-Request-Id 响应头里的是同一个请求 ID */
  requestId: string;
  /** 调用方请求的模型名；它和 model 不同时，说明请求经路由转发 */
  requestedModel: string;
  /** 这次请求在上游那边使用的模型名 */
  model: string;
  /** 命中的路由名；按模型名直接找上游时是空串 */
  route: string;
  family: string;
  upstream: string;
  before: string;
  after: string;
  changes: TransformChange[];
  /** 这次尝试失败的原因；成功时没有这个字段 */
  error?: string;
}
