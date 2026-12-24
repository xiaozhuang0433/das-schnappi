import { requestJson } from '@/api/http';
import type { Upstream, UpstreamModel, UpstreamStatus } from '@/types/upstream';

/** 配置里的全部上游（不含实时状态） */
export function fetchUpstreams(): Promise<Upstream[]> {
  return requestJson<Upstream[]>('/api/v1/upstreams');
}

/** 实时探测一个上游 */
export function fetchUpstreamStatus(id: string): Promise<UpstreamStatus> {
  return requestJson<UpstreamStatus>(`/api/v1/upstreams/${encodeURIComponent(id)}/status`);
}

/** 向上游实时拉取模型列表 */
export function fetchUpstreamModels(id: string): Promise<UpstreamModel[]> {
  return requestJson<UpstreamModel[]>(`/api/v1/upstreams/${encodeURIComponent(id)}/models`);
}
