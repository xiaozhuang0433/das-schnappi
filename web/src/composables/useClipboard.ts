import { onUnmounted, ref } from 'vue';

export function useClipboard(resetMs = 1800) {
  const copiedKey = ref('');
  let timer: ReturnType<typeof setTimeout> | undefined;

  async function writeText(text: string): Promise<void> {
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      const ta = document.createElement('textarea');
      ta.value = text;
      ta.style.position = 'fixed';
      ta.style.opacity = '0';
      document.body.appendChild(ta);
      ta.select();
      document.execCommand('copy');
      document.body.removeChild(ta);
    }
  }

  async function copy(key: string, text: string): Promise<void> {
    await writeText(text);
    copiedKey.value = key;
    if (timer) clearTimeout(timer);
    timer = setTimeout(() => {
      if (copiedKey.value === key) copiedKey.value = '';
    }, resetMs);
  }

  onUnmounted(() => {
    if (timer) clearTimeout(timer);
  });

  return { copiedKey, copy, writeText };
}
