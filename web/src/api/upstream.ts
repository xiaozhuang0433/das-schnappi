import { jsonBody, requestJson } from '@/api/http';
import type { Upstream, UpstreamInput, UpstreamModel, UpstreamStatus } from '@/types/upstream';

/** 全部上游（不含实时状态），按添加的先后排列 */
export function fetchUpstreams(): Promise<Upstream[]> {
  return requestJson<Upstream[]>('/api/v1/upstreams');
}

/** 添加一个上游，排在最后。添加之后马上能用来转发请求 */
export function createUpstream(input: UpstreamInput): Promise<Upstream> {
  return requestJson<Upstream>('/api/v1/upstreams', jsonBody('POST', input));
}

/** 修改一个上游的名称、类型和地址，改完立即生效。id 不能改 */
export function updateUpstream(id: string, input: UpstreamInput): Promise<Upstream> {
  return requestJson<Upstream>(`/api/v1/upstreams/${encodeURIComponent(id)}`, jsonBody('PUT', input));
}

/** 删除一个上游 */
export async function deleteUpstream(id: string): Promise<void> {
  await requestJson<{ ok: true }>(`/api/v1/upstreams/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

/** 实时探测一个上游 */
export function fetchUpstreamStatus(id: string): Promise<UpstreamStatus> {
  return requestJson<UpstreamStatus>(`/api/v1/upstreams/${encodeURIComponent(id)}/status`);
}

/** 向上游实时拉取模型列表 */
export function fetchUpstreamModels(id: string): Promise<UpstreamModel[]> {
  return requestJson<UpstreamModel[]>(`/api/v1/upstreams/${encodeURIComponent(id)}/models`);
}
