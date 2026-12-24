import { onMounted, onUnmounted, ref } from 'vue';

/** 每 3~7 秒眨一次眼（150ms 闭合），尊重系统「减弱动态效果」 */
export function useBlink() {
  const blinking = ref(false);
  let t1: ReturnType<typeof setTimeout> | undefined;
  let t2: ReturnType<typeof setTimeout> | undefined;

  const schedule = () => {
    t1 = setTimeout(() => {
      blinking.value = true;
      t2 = setTimeout(() => {
        blinking.value = false;
        schedule();
      }, 150);
    }, 3000 + Math.random() * 4000);
  };

  onMounted(() => {
    if (!window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
      schedule();
    }
  });

  onUnmounted(() => {
    if (t1) clearTimeout(t1);
    if (t2) clearTimeout(t2);
  });

  return blinking;
}
