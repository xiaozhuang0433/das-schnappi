import { jsonBody, requestJson } from '@/api/http';
import type { SessionState } from '@/types/auth';

/** 当前的登录态。服务端启用了登录而当前没有登录时，抛出 HttpError(401) */
export function fetchSession(): Promise<SessionState> {
  return requestJson<SessionState>('/api/auth/session');
}

export function loginRequest(username: string, password: string): Promise<SessionState> {
  return requestJson<SessionState>('/api/auth/login', jsonBody('POST', { username, password }));
}

/**
 * 网关还没有任何账号时，用启动日志里的设置码创建第一个账号，并登录。
 * 设置码不对时抛出 HttpError(401)，已经有账号时是 HttpError(409)
 */
export function setupRequest(username: string, password: string, code: string): Promise<SessionState> {
  return requestJson<SessionState>('/api/auth/setup', jsonBody('POST', { username, password, code }));
}

/** 改当前登录账号的密码。现在的密码不对时抛出 HttpError(401) */
export async function changePasswordRequest(current: string, next: string): Promise<void> {
  await requestJson<{ ok: true }>('/api/auth/password', jsonBody('PUT', { current, new: next }));
}

export async function logoutRequest(): Promise<void> {
  await requestJson<{ ok: true }>('/api/auth/logout', jsonBody('POST', {}));
}
