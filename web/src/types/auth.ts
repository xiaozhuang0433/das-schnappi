/** GET /api/auth/session 的响应 */
export interface SessionState {
  /** 服务端是否启用了登录（配置了账号才会启用） */
  enabled: boolean;
  /** 当前登录的账号；没有启用登录或没有登录时没有这个字段 */
  username?: string;
}
