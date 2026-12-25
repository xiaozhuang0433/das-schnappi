/** 一个调用密钥在列表里的样子（GET /api/v1/api-keys 的一项）。不含密钥本身：服务端只存它的哈希 */
export interface APIKeyItem {
  id: number;
  /** 这个密钥给谁、做什么用 */
  name: string;
  /** ISO 8601 格式 */
  createdAt: string;
}

/** POST /api/v1/api-keys 的响应。key 是密钥本身，只在这一次响应里出现，之后无从找回 */
export interface CreatedAPIKey extends APIKeyItem {
  key: string;
}
