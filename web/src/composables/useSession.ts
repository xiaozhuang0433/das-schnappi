import { ref } from 'vue';
import {
  changePasswordRequest,
  fetchSession,
  loginRequest,
  logoutRequest,
  setupRequest,
} from '@/api/auth';
import { HttpError } from '@/api/http';
import type { SessionState } from '@/types/auth';

// 模块级的共享状态：整个应用只有这一份
/** 当前登录的账号；没有登录或没有启用登录时为 null */
const user = ref<string | null>(null);
/** 服务端是否启用了登录；还没有问过服务端时为 null */
const loginEnabled = ref<boolean | null>(null);

let pending: Promise<boolean> | null = null;

function accept(state: SessionState): void {
  loginEnabled.value = state.enabled;
  user.value = state.enabled ? (state.username ?? null) : null;
}

/**
 * 向服务端确认一次登录态。每次切页都会调用，结果不在前端缓存：
 * 网关重启后会话就没了，这个人下一次切页就会被送回登录页。
 *
 * 返回 true 表示可以继续访问页面（已登录，或者服务端没有启用登录）。
 */
export async function ensureSession(): Promise<boolean> {
  if (!pending) {
    pending = fetchSession()
      .then((state) => {
        accept(state);
        return true;
      })
      .catch((err: unknown) => {
        if (err instanceof HttpError && err.status === 401) {
          // 只有服务端明确回 401 才算没登录
          user.value = null;
          loginEnabled.value = true;
          return false;
        }
        // 网络异常：沿用上一次的结果，不因为一次抖动把人踢去登录页
        return loginEnabled.value === false || user.value !== null;
      })
      .finally(() => {
        pending = null;
      });
  }
  return pending;
}

/** 登录；账号密码不对时抛出 HttpError，message 可以直接展示 */
export async function login(username: string, password: string): Promise<void> {
  accept(await loginRequest(username, password));
}

/**
 * 网关还没有任何账号时，用启动日志里的设置码创建第一个账号，并登录。
 * 设置码不对、短时间内试的次数太多时抛出 HttpError，message 可以直接展示
 */
export async function setup(username: string, password: string, code: string): Promise<void> {
  accept(await setupRequest(username, password, code));
}

/** 改当前登录账号的密码；现在的密码不对时抛出 HttpError。登录态不变 */
export async function changePassword(current: string, next: string): Promise<void> {
  await changePasswordRequest(current, next);
}

/** 退出登录，并清掉本地的登录态 */
export async function logout(): Promise<void> {
  try {
    await logoutRequest();
  } catch {
    // 网络异常时服务端的会话还在（最长保留 7 天）；本地照常回到未登录的状态
  }
  user.value = null;
  loginEnabled.value = true;
}

export function useSession() {
  return { user, loginEnabled, ensureSession, login, logout, setup, changePassword };
}
