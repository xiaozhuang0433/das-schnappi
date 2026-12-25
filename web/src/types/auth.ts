/** GET /api/auth/session 的响应 */
export interface SessionState {
  /** 服务端是否启用了登录（有至少一个账号才会启用） */
  enabled: boolean;
  /** 当前登录的账号；没有启用登录或没有登录时没有这个字段 */
  username?: string;
}

/** 一个登录账号（GET /api/v1/users 的一项）。密码不在里面，连哈希也不在 */
export interface Account {
  username: string;
  /** ISO 8601 格式 */
  createdAt: string;
  updatedAt: string;
}
