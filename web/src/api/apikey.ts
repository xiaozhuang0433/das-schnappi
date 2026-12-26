import { jsonBody, requestJson } from '@/api/http';
import type { APIKeyItem, CreatedAPIKey } from '@/types/apikey';

/** 全部调用密钥（不含密钥本身）。一个都没有表示调用模型的接口不校验调用方 */
export function fetchAPIKeys(): Promise<APIKeyItem[]> {
  return requestJson<APIKeyItem[]>('/api/v1/api-keys');
}

/** 创建一个调用密钥。返回的 key 只在这时出现一次，之后无从找回 */
export function createAPIKey(name: string): Promise<CreatedAPIKey> {
  return requestJson<CreatedAPIKey>('/api/v1/api-keys', jsonBody('POST', { name }));
}

/** 删除一个调用密钥。之后用它发来的请求一律被拒绝 */
export async function deleteAPIKey(id: number): Promise<void> {
  await requestJson<{ ok: true }>(`/api/v1/api-keys/${id}`, { method: 'DELETE' });
}
