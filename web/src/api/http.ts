/** 后端返回的非 2xx 响应。message 是可以直接展示给使用者的说明 */
export class HttpError extends Error {
  status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = 'HttpError';
    this.status = status;
  }
}

/** 发请求并解析 JSON 响应；网络异常或非 2xx 时抛出 HttpError */
export async function requestJson<T>(url: string, init?: RequestInit): Promise<T> {
  let resp: Response;
  try {
    resp = await fetch(url, { credentials: 'same-origin', ...init });
  } catch {
    throw new HttpError(0, '网络异常，请稍后重试');
  }
  // 后端出错时响应体是 { error: 说明 }
  const data = await resp.json().catch(() => ({}));
  if (!resp.ok) {
    const detail = typeof data?.error === 'string' ? data.error : '';
    throw new HttpError(resp.status, detail || resp.statusText || `请求失败（HTTP ${resp.status}）`);
  }
  return data as T;
}

/** 构造一个发 JSON 的请求 */
export function jsonBody(method: string, body: unknown): RequestInit {
  return { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) };
}
