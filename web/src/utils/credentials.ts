/** 服务端对账号名的要求（字母、数字、. _ @ -，1 到 64 个字符） */
const USERNAME_PATTERN = /^[A-Za-z0-9_.@-]{1,64}$/;
/** 密码的最短长度（按字符数算） */
export const MIN_PASSWORD_LEN = 6;

/**
 * 检查账号和两次输入的密码，有问题时返回给人看的说明，没问题返回空串。
 * 和服务端的检查是同一套要求：在这里先拦一道，省得等一个来回
 */
export function checkNewCredentials(username: string, password: string, confirm: string): string {
  if (!username) return '请输入账号';
  if (!USERNAME_PATTERN.test(username)) return '账号只能由字母、数字、. _ @ - 组成，长度 1 到 64 个字符';
  return checkNewPassword(password, confirm);
}

/** 检查两次输入的新密码，有问题时返回说明，没问题返回空串 */
export function checkNewPassword(password: string, confirm: string): string {
  if ([...password].length < MIN_PASSWORD_LEN) return `密码至少 ${MIN_PASSWORD_LEN} 个字符`;
  if (password !== confirm) return '两次输入的密码不一致';
  return '';
}
