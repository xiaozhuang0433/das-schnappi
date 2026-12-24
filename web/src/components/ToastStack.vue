<script setup lang="ts">
export type ToastType = 'info' | 'success' | 'error';

export interface ToastItem {
  id: number;
  text: string;
  type: ToastType;
}

const TOAST_TONE: Record<ToastType, string> = {
  info: 'bg-slate-900 text-white',
  success: 'bg-emerald-600 text-white',
  error: 'bg-red-600 text-white',
};

defineProps<{
  toasts: ToastItem[];
}>();
</script>

<template>
  <div aria-live="polite" class="fixed bottom-6 inset-x-0 z-[80] flex flex-col items-center gap-2 px-4 pointer-events-none">
    <TransitionGroup name="rise">
      <div
        v-for="t in toasts"
        :key="t.id"
        class="pointer-events-auto max-w-full sm:max-w-[620px] px-4 py-2.5 rounded-lg text-[13px] leading-5 shadow-lg shadow-slate-900/15 whitespace-pre-line"
        :class="TOAST_TONE[t.type]"
      >{{ t.text }}</div>
    </TransitionGroup>
  </div>
</template>
