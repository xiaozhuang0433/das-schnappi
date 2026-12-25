import { onUnmounted, ref } from 'vue';
import type { ToastItem, ToastType } from '@/types/toast';

/**
 * 页面级的轻提示，和 <ToastStack :toasts="toasts" /> 配合使用：
 *
 *   const { toasts, toast } = useToasts();
 *   toast('已保存，立即生效');
 *   toast(err.message, 'error');
 *
 * 提示到时间自己消失，离开页面时一并清掉。服务端给的说明已经写明原因，原样传入，不要再加前缀。
 */
export function useToasts() {
  const toasts = ref<ToastItem[]>([]);
  const timers = new Map<number, ReturnType<typeof setTimeout>>();
  let nextId = 1;

  function dismiss(id: number): void {
    const timer = timers.get(id);
    if (timer) clearTimeout(timer);
    timers.delete(id);
    toasts.value = toasts.value.filter((item) => item.id !== id);
  }

  /** 弹一条提示。出错的文字通常更长，多停留一会儿 */
  function toast(text: string, type: ToastType = 'success'): void {
    const id = nextId++;
    toasts.value = [...toasts.value, { id, text, type }];
    timers.set(id, setTimeout(() => dismiss(id), type === 'error' ? 5600 : 3200));
  }

  onUnmounted(() => {
    timers.forEach((timer) => clearTimeout(timer));
    timers.clear();
  });

  return { toasts, toast, dismiss };
}
