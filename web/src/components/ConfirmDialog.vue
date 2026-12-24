<script setup lang="ts">
export interface ConfirmState {
  title: string;
  message: string;
  cancelText: string;
  confirmText: string;
  danger: boolean;
}

defineProps<{
  state: ConfirmState | null;
}>();

const emit = defineEmits<{
  settle: [ok: boolean];
}>();
</script>

<template>
  <Transition name="fade">
    <div v-if="state" class="overlay !z-[60]" @click="emit('settle', false)"></div>
  </Transition>
  <Transition name="pop">
    <div v-if="state" class="fixed inset-0 z-[70] flex items-center justify-center p-4 pointer-events-none">
      <div role="alertdialog" aria-modal="true" :aria-label="state.title" class="modal-body !max-w-[440px] p-6">
        <h2 class="text-[15px] font-semibold text-slate-900">{{ state.title }}</h2>
        <p class="mt-2 text-[13px] leading-6 text-slate-600">{{ state.message }}</p>
        <div class="mt-6 flex justify-end gap-2">
          <button type="button" class="btn btn-secondary" @click="emit('settle', false)">{{ state.cancelText }}</button>
          <button
            type="button"
            class="btn"
            :class="state.danger ? 'btn-danger' : 'btn-primary'"
            @click="emit('settle', true)"
          >{{ state.confirmText }}</button>
        </div>
      </div>
    </div>
  </Transition>
</template>
