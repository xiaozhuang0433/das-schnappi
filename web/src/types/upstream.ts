/** 配置里的一个上游（AI 服务） */
export interface Upstream {
  /** 网关内的唯一标识 */
  id: string;
  /** 显示名称；可能为空，为空时直接显示 id */
  name: string;
  /** 上游类型，决定网关用哪个适配器和它通信，如 ollama */
  type: string;
  baseUrl: string;
}

/** 一次实时探测的结论 */
export interface UpstreamStatus {
  status: 'up' | 'down';
  /** 探测请求的往返耗时（毫秒），不可用时为 0 */
  latencyMs: number;
  /** 上游服务的版本号，取不到时没有这个字段 */
  version?: string;
  /** 不可用的原因 */
  detail?: string;
}

/** 上游提供的一个模型（网关归一之后的表示） */
export interface UpstreamModel {
  /** 调用这个上游时要传的模型名 */
  id: string;
  family?: string;
  parameterSize?: string;
  quantization?: string;
  sizeBytes?: number;
  /** 修改时间，ISO 8601 格式 */
  modifiedAt?: string;
}
