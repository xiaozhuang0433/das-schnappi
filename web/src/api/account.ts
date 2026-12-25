import { jsonBody, requestJson } from '@/api/http';
import type { Account } from '@/types/auth';

/** 全部登录账号。没有启用登录时（一个账号都没有）返回空数组 */
export function fetchAccounts(): Promise<Account[]> {
  return requestJson<Account[]>('/api/v1/users');
}

/** 添加一个登录账号，添加之后马上能登录 */
export async function createAccount(username: string, password: string): Promise<void> {
  await requestJson<{ ok: true }>('/api/v1/users', jsonBody('POST', { username, password }));
}

/** 重置一个账号的密码。它已经在别处登录的会话随之失效 */
export async function resetAccountPassword(username: string, password: string): Promise<void> {
  await requestJson<{ ok: true }>(
    `/api/v1/users/${encodeURIComponent(username)}`,
    jsonBody('PUT', { password }),
  );
}

/** 删除一个账号，它还没过期的会话随之失效。最后一个账号不能删 */
export async function deleteAccount(username: string): Promise<void> {
  await requestJson<{ ok: true }>(`/api/v1/users/${encodeURIComponent(username)}`, { method: 'DELETE' });
}
