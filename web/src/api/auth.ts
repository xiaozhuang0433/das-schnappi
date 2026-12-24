import { jsonBody, requestJson } from '@/api/http';
import type { SessionState } from '@/types/auth';

/** 当前的登录态。服务端启用了登录而当前没有登录时，抛出 HttpError(401) */
export function fetchSession(): Promise<SessionState> {
  return requestJson<SessionState>('/api/auth/session');
}

export function loginRequest(username: string, password: string): Promise<SessionState> {
  return requestJson<SessionState>('/api/auth/login', jsonBody('POST', { username, password }));
}

export async function logoutRequest(): Promise<void> {
  await requestJson<{ ok: true }>('/api/auth/logout', jsonBody('POST', {}));
}
