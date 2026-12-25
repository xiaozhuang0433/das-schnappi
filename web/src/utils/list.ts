/**
 * 把文本框里写的几项名称拆成一组：换行、逗号（中英文）、顿号、空格都算分隔符。
 * 去掉空项和重复的，保持原来的先后
 */
export function splitList(text: string): string[] {
  const items = text
    .split(/[\n\r,，、\s]+/)
    .map((item) => item.trim())
    .filter(Boolean);
  return [...new Set(items)];
}

/** splitList 的反操作：一组名称写回文本框，一行一项 */
export function joinList(items: string[]): string {
  return items.join('\n');
}
