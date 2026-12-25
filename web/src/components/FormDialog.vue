<script setup lang="ts">
import { nextTick, ref, watch } from 'vue';

// open 控制显示与隐藏。组件本身一直挂着（父组件不要用 v-if 包住它），否则进出的过渡播不出来
const props = defineProps<{
  open: boolean;
  title: string;
  submitText: string;
  /** 宽弹窗：表单里有并排的多列（比如一行好几个输入框的列表）时用。窄屏上一样占满宽度 */
  wide?: boolean;
  /** 正在提交：按钮显示进度，期间不能重复提交，也不能关掉 */
  busy?: boolean;
  /** 出错时的说明，直接显示在表单下面 */
  error?: string;
}>();

const emit = defineEmits<{
  cancel: [];
  submit: [];
  /** 使用者改动了表单里的内容：带着出错说明的时候，父组件据此把说明收起（改了之后再提交才知道还有没有问题） */
  clear: [];
}>();

const form = ref<HTMLFormElement | null>(null);

// 打开时把焦点放到第一个输入框上
watch(
  () => props.open,
  async (open) => {
    if (!open) return;
    await nextTick();
    form.value?.querySelector<HTMLInputElement>('input:not([disabled]), textarea, select')?.focus();
  },
  { immediate: true, flush: 'post' },
);

// open 为 false 时表单正在淡出（关闭之后的十几毫秒里它还在页面上）：这时忽略一切操作，
// 否则前一个弹窗还没淡完就被点到了，会拿着它旧的状态再提交一次
function cancel(): void {
  if (props.open && !props.busy) emit('cancel');
}

function submit(): void {
  if (props.open && !props.busy) emit('submit');
}

// 改动任何一项就把上一次的出错说明收起：留着会让人以为改了之后还是不对
function onInput(): void {
  if (props.error) emit('clear');
}
</script>

<template>
  <Transition name="fade">
    <div v-if="open" class="overlay !z-[60]" @click="cancel"></div>
  </Transition>
  <Transition name="pop">
    <div v-if="open" class="fixed inset-0 z-[70] flex items-center justify-center p-4 pointer-events-none">
      <!-- 不用浏览器自带的校验提示：和登录页一样，要求写在字段下面，出错时统一显示 error -->
      <form
        ref="form"
        role="dialog"
        aria-modal="true"
        :aria-label="title"
        class="modal-body p-6 max-h-[calc(100dvh-2rem)] overflow-y-auto"
        :class="wide ? '!max-w-[720px]' : '!max-w-[460px]'"
        novalidate
        @submit.prevent="submit"
        @input="onInput"
        @change="onInput"
        @keydown.esc="cancel"
      >
        <h2 class="text-[15px] font-semibold text-slate-900">{{ title }}</h2>
        <div class="mt-5 space-y-4">
          <slot></slot>
        </div>
        <p v-if="error" class="mt-4 text-[13px] leading-6 text-red-700" role="alert">{{ error }}</p>
        <div class="mt-6 flex flex-wrap items-center justify-end gap-2">
          <!-- 靠左的次要操作，如「恢复默认」 -->
          <div v-if="$slots.actions" class="mr-auto">
            <slot name="actions"></slot>
          </div>
          <button type="button" class="btn btn-secondary" :disabled="busy" @click="cancel">取消</button>
          <button type="submit" class="btn btn-primary" :disabled="busy">{{ busy ? '处理中…' : submitText }}</button>
        </div>
      </form>
    </div>
  </Transition>
</template>
