/**
 * 把一次请求的异常变成给人看的说明。服务端出错时给的说明已经写明是哪一步失败，原样返回，
 * 页面上不要再加一层「××失败：」的前缀；拿不到说明时（程序问题）用 fallback
 */
export function errorMessage(err: unknown, fallback: string): string {
  return err instanceof Error && err.message ? err.message : fallback;
}
