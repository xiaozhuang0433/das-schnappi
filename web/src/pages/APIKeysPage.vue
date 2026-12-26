<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { createAPIKey, deleteAPIKey, fetchAPIKeys } from '@/api/apikey';
import AppIcon from '@/components/AppIcon.vue';
import ConfirmDialog from '@/components/ConfirmDialog.vue';
import type { ConfirmState } from '@/components/ConfirmDialog.vue';
import FormDialog from '@/components/FormDialog.vue';
import ToastStack from '@/components/ToastStack.vue';
import { useClipboard } from '@/composables/useClipboard';
import { useToasts } from '@/composables/useToasts';
import type { APIKeyItem, CreatedAPIKey } from '@/types/apikey';
import { errorMessage } from '@/utils/error';
import { formatTime } from '@/utils/format';

const { toasts, toast } = useToasts();
const { copiedKey, copy } = useClipboard();

/** 服务端对密钥名称的长度上限（按字符数算） */
const MAX_NAME_LEN = 64;

// ---------- 列表 ----------
const keys = ref<APIKeyItem[]>([]);
const loading = ref(true);
const loadError = ref('');

async function load(): Promise<void> {
  loading.value = true;
  loadError.value = '';
  try {
    keys.value = await fetchAPIKeys();
  } catch (err) {
    loadError.value = errorMessage(err, '加载失败');
  } finally {
    loading.value = false;
  }
}

// ---------- 刚创建的密钥 ----------
// 密钥本身只在这时拿得到一次。它只放在内存里，不写进 localStorage 之类的任何地方：离开这个页面就没了
const created = ref<CreatedAPIKey | null>(null);

// 调用示例。地址用当前打开控制台的地址，它就是网关的地址
const curlExample = computed(() => {
  if (!created.value) return '';
  const body = JSON.stringify({ model: 'qwen2.5:7b', messages: [{ role: 'user', content: '你好' }] });
  return [
    `curl ${window.location.origin}/v1/chat/completions`,
    `  -H "Authorization: Bearer ${created.value.key}"`,
    '  -H "Content-Type: application/json"',
    `  -d '${body}'`,
  ].join(' \\\n');
});

// ---------- 创建（弹窗）----------
const dialogOpen = ref(false);
const keyName = ref('');
const saving = ref(false);
const formError = ref('');

function openCreate(): void {
  keyName.value = '';
  formError.value = '';
  dialogOpen.value = true;
}

async function submitCreate(): Promise<void> {
  if (saving.value) return;
  const name = keyName.value.trim();
  if (!name) {
    formError.value = '请给这个密钥起个名字，说明给谁、做什么用';
    return;
  }
  if ([...name].length > MAX_NAME_LEN) {
    formError.value = `名称最长 ${MAX_NAME_LEN} 个字符`;
    return;
  }
  saving.value = true;
  formError.value = '';
  try {
    created.value = await createAPIKey(name);
    dialogOpen.value = false;
    toast(`已创建密钥「${name}」，现在就能用`);
    await load();
  } catch (err) {
    formError.value = errorMessage(err, '创建失败，请稍后再试');
  } finally {
    saving.value = false;
  }
}

// ---------- 删除（确认弹窗）----------
const deleting = ref<APIKeyItem | null>(null);

const confirmDelete = computed<ConfirmState | null>(() =>
  deleting.value
    ? {
        title: `删除密钥「${deleting.value.name}」？`,
        message: '之后用它发来的请求会立即被拒绝。密钥本身没法找回，需要的话重新创建一个。',
        cancelText: '取消',
        confirmText: '删除',
        danger: true,
      }
    : null,
);

async function onSettle(ok: boolean): Promise<void> {
  const key = deleting.value;
  deleting.value = null;
  if (!ok || !key) return;
  try {
    await deleteAPIKey(key.id);
    toast(`已删除密钥「${key.name}」`);
    if (created.value?.id === key.id) created.value = null;
    await load();
  } catch (err) {
    toast(errorMessage(err, '删除失败，请稍后再试'), 'error');
  }
}

onMounted(load);
</script>

<template>
  <main class="flex-1 w-full max-w-6xl mx-auto px-4 sm:px-6 pt-6 sm:pt-10 pb-12 space-y-8">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-slate-900">调用密钥</h1>
        <p class="mt-1.5 text-[13px] leading-6 text-slate-500 max-w-[52em]">
          调用网关对外的接口（对话、文本补全、Responses、向量、重排、音频，Anthropic 和 Ollama 写法的也在内）时带上密钥，放在请求头里：<code class="font-mono text-slate-700">Authorization: Bearer &lt;密钥&gt;</code>。
          一个调用方一个密钥，名称写明给谁、做什么用，它会出现在访问日志里。创建和删除都立即生效，不用重启网关。
          它和登录账号是两套：登录管控制台，密钥管调用模型的接口，互相不能代替。
        </p>
      </div>
      <button type="button" class="btn btn-primary" @click="openCreate">创建密钥</button>
    </div>

    <!-- 刚创建的密钥：只显示这一次 -->
    <section v-if="created" aria-labelledby="created-title" class="panel border-brand/40 p-5 sm:p-6">
      <div class="flex flex-wrap items-start justify-between gap-3">
        <div class="min-w-0">
          <h2 id="created-title" class="text-[15px] font-semibold text-slate-900">密钥已创建，请现在保存</h2>
          <p class="mt-1 text-[13px] leading-6 text-slate-600 max-w-[46em]">
            它只显示这一次：服务端只保存它的哈希，关掉或离开这个页面之后就再也看不到了。丢了就删掉这个密钥，重新创建一个。
          </p>
        </div>
        <button type="button" class="btn btn-secondary" @click="created = null">我已保存</button>
      </div>

      <div class="mt-4 flex flex-col sm:flex-row gap-2">
        <input
          class="field font-mono"
          :value="created.key"
          readonly
          aria-label="新创建的密钥"
          @focus="($event.target as HTMLInputElement).select()"
        />
        <button type="button" class="btn btn-secondary sm:w-28 shrink-0" @click="copy('key', created.key)">
          {{ copiedKey === 'key' ? '已复制' : '复制密钥' }}
        </button>
      </div>

      <div class="mt-5">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h3 class="text-xs font-medium text-slate-500">怎么用</h3>
          <button
            type="button"
            class="text-xs font-medium text-brand hover:text-brand-hover transition-colors"
            @click="copy('curl', curlExample)"
          >{{ copiedKey === 'curl' ? '已复制' : '复制示例' }}</button>
        </div>
        <pre class="mt-2 rounded-lg bg-slate-50 border border-slate-200/90 p-4 text-[12.5px] leading-5 font-mono text-slate-800 overflow-x-auto">{{ curlExample }}</pre>
      </div>
    </section>

    <!-- 全部密钥 -->
    <section aria-labelledby="keys-title">
      <h2 id="keys-title" class="text-lg font-semibold tracking-tight text-slate-900">全部密钥</h2>
      <div class="panel mt-4 overflow-hidden">
        <p v-if="loading && !keys.length" class="p-6 text-sm text-slate-500" aria-busy="true">正在读取密钥…</p>

        <div v-else-if="loadError && !keys.length" class="p-8 text-center">
          <p class="text-sm text-red-700">密钥读取失败：{{ loadError }}</p>
          <button type="button" class="btn btn-secondary mt-4" @click="load">重试</button>
        </div>

        <div v-else-if="!keys.length" class="p-6 sm:p-8">
          <h3 class="text-[15px] font-semibold text-slate-900">还没有调用密钥</h3>
          <p class="mt-1.5 text-[13px] leading-6 text-slate-600 max-w-[46em]">
            一个密钥都没有时，调用模型的接口不校验调用方：任何能访问到网关端口的人都能通过它调用上游的模型，
            只在本机或可信的内网里这样用。创建一个密钥之后，调用方就必须带上其中一个。
          </p>
          <button type="button" class="btn btn-primary mt-4" @click="openCreate">创建密钥</button>
        </div>

        <ul v-else class="divide-y divide-slate-100">
          <li
            v-for="key in keys"
            :key="key.id"
            class="grid grid-cols-1 md:grid-cols-[minmax(0,1fr)_auto] gap-x-6 gap-y-3 px-5 sm:px-6 py-4"
          >
            <div class="flex items-center gap-3 min-w-0">
              <span
                class="w-9 h-9 rounded-full bg-brand-soft text-brand flex items-center justify-center shrink-0"
                aria-hidden="true"
              >
                <AppIcon name="key" />
              </span>
              <div class="min-w-0">
                <div class="text-sm font-medium text-slate-900 break-all">{{ key.name }}</div>
                <p class="mt-0.5 text-xs text-slate-500">创建于 {{ formatTime(key.createdAt) }}</p>
              </div>
            </div>
            <div class="flex items-center md:justify-end">
              <button type="button" class="btn btn-ghost-danger" @click="deleting = key">删除</button>
            </div>
          </li>
        </ul>
      </div>
      <p v-if="keys.length" class="mt-2 text-xs leading-5 text-slate-500">
        列表里只有名称和时间：密钥本身没法再看，它的哈希也不会给出来。
      </p>
    </section>

    <!-- 创建密钥 -->
    <FormDialog
      :open="dialogOpen"
      title="创建密钥"
      submit-text="创建"
      :busy="saving"
      :error="formError"
      @cancel="dialogOpen = false"
      @clear="formError = ''"
      @submit="submitCreate"
    >
      <div>
        <label for="key-name" class="field-label">名称</label>
        <input
          id="key-name"
          v-model="keyName"
          class="field"
          placeholder="如：我的笔记本、公司的 CI"
          autocomplete="off"
        />
        <p class="field-hint">说明给谁、做什么用，会出现在访问日志里。最长 {{ MAX_NAME_LEN }} 个字符。</p>
      </div>
      <p class="text-[13px] leading-6 text-slate-600">创建之后密钥只显示一次，请当场保存好。</p>
    </FormDialog>

    <ConfirmDialog :state="confirmDelete" @settle="onSettle" />
    <ToastStack :toasts="toasts" />
  </main>
</template>
