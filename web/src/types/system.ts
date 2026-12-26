/** GET /api/v1/system/info 的响应：网关自身的信息 */
export interface SystemInfo {
  name: string;
  version: string;
  goVersion: string;
  /** 启动时间，ISO 8601 格式 */
  startedAt: string;
  uptimeSeconds: number;
  /** 实际监听的地址，配置成 ":11435" 时原样返回 */
  addr: string;
  logLevel: string;
  /** 配置了的调用密钥个数；0 表示调用模型的接口（/v1/… 和 Ollama 写法的 /api/chat 这些）没有鉴权 */
  apiKeys: number;
}
