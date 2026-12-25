import type { Upstream } from '@/types/upstream';

/** 上游的显示名称：有名称用名称，没有就用标识。列表里找不到这个标识时也原样显示标识 */
export function upstreamName(upstreams: Upstream[], id: string): string {
  const found = upstreams.find((u) => u.id === id);
  return found && found.name ? found.name : id;
}
