import { jsonBody, requestJson } from '@/api/http';
import type { Route, RouteInput, RouteLookup, RouteTargetInput } from '@/types/route';

/** 全部路由，按添加的先后排列 */
export function fetchRoutes(): Promise<Route[]> {
  return requestJson<Route[]>('/api/v1/routes');
}

/** 添加一条路由。添加之后，用它的名字来的请求马上按它走 */
export function createRoute(input: RouteInput): Promise<Route> {
  return requestJson<Route>('/api/v1/routes', jsonBody('POST', input));
}

/** 修改一条路由的目标，改完立即生效。名字是它的标识，不能改 */
export function updateRoute(name: string, targets: RouteTargetInput[]): Promise<Route> {
  return requestJson<Route>(`/api/v1/routes/${encodeURIComponent(name)}`, jsonBody('PUT', { targets }));
}

/** 删除一条路由。之后用这个名字来的请求，按没有路由的办法找上游 */
export async function deleteRoute(name: string): Promise<void> {
  await requestJson<{ ok: true }>(`/api/v1/routes/${encodeURIComponent(name)}`, { method: 'DELETE' });
}

/**
 * 查一个模型名的去处：命中了路由，还是按模型名直接找上游。查不到不算错，原因在响应的 error 里。
 * 直接找上游时服务端要对照各上游的模型列表，可能稍慢
 */
export function lookupRoute(model: string): Promise<RouteLookup> {
  return requestJson<RouteLookup>(`/api/v1/routes/lookup?model=${encodeURIComponent(model)}`);
}
