<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { createUpstream, deleteUpstream, fetchUpstreams, updateUpstream } from '@/api/upstream';
import ConfirmDialog from '@/components/ConfirmDialog.vue';
import type { ConfirmState } from '@/components/ConfirmDialog.vue';
import FormDialog from '@/components/FormDialog.vue';
import ToastStack from '@/components/ToastStack.vue';
import UpstreamCard from '@/components/UpstreamCard.vue';
import { useToasts } from '@/composables/useToasts';
import type { Upstream, UpstreamInput } from '@/types/upstream';
import { errorMessage } from '@/utils/error';

const { toasts, toast } = useToasts();

/** 可选的上游类型。目前只有 Ollama 一种 */
const TYPES = [{ value: 'ollama', label: 'Ollama', placeholder: 'http://127.0.0.1:11434' }];

const emptyForm = (): UpstreamInput => ({ id: '', name: '', type: TYPES[0].value, baseUrl: '' });

const upstreams = ref<Upstream[]>([]);
const loading = ref(true);
const error = ref('');
// 每次加一，页面上每个上游卡片看到变化就会重新探测
const refreshSeq = ref(0);

// load 重新读取上游列表；recheck 为 true 时让各卡片再探测一次
async function load(recheck = false): Promise<void> {
  loading.value = true;
  error.value = '';
  try {
    upstreams.value = await fetchUpstreams();
    if (recheck) refreshSeq.value++;
  } catch (err) {
    error.value = errorMessage(err, '加载失败');
  } finally {
    loading.value = false;
  }
}

// ---------- 添加、修改（弹窗）----------
/** 正在修改的上游；为 null 表示是添加 */
const editing = ref<Upstream | null>(null);
const dialogOpen = ref(false);
const form = ref<UpstreamInput>(emptyForm());
const saving = ref(false);
const formError = ref('');

const dialogTitle = computed(() =>
  editing.value ? `修改上游 ${editing.value.name || editing.value.id}` : '添加上游',
);

// 类型下拉框的选项：正在修改的上游是没登记过的类型时（以后的版本才会支持），原样列出来，不悄悄把它换掉
const typeOptions = computed(() => {
  const known = TYPES.some((t) => t.value === form.value.type);
  return known ? TYPES : [...TYPES, { value: form.value.type, label: form.value.type, placeholder: 'http://' }];
});
const urlPlaceholder = computed(() => typeOptions.value.find((t) => t.value === form.value.type)?.placeholder ?? 'http://');

function openAdd(): void {
  editing.value = null;
  form.value = emptyForm();
  formError.value = '';
  dialogOpen.value = true;
}

function openEdit(upstream: Upstream): void {
  editing.value = upstream;
  form.value = { id: upstream.id, name: upstream.name, type: upstream.type, baseUrl: upstream.baseUrl };
  formError.value = '';
  dialogOpen.value = true;
}

async function submitDialog(): Promise<void> {
  if (saving.value) return;
  const input: UpstreamInput = {
    id: form.value.id.trim(),
    name: form.value.name.trim(),
    type: form.value.type,
    baseUrl: form.value.baseUrl.trim(),
  };
  // 取值的细节（标识的写法、地址的格式）由服务端检查，它给的说明更准确；这里只拦明显的空项
  const problem = !input.baseUrl ? '请填写地址' : !input.id && !editing.value ? '请填写标识' : '';
  if (problem) {
    formError.value = problem;
    return;
  }
  saving.value = true;
  formError.value = '';
  try {
    if (editing.value) {
      await updateUpstream(editing.value.id, input);
      toast(`已修改上游 ${input.name || editing.value.id}，立即生效`);
    } else {
      await createUpstream(input);
      toast(`已添加上游 ${input.name || input.id}，现在就能用它转发请求`);
    }
    dialogOpen.value = false;
    await load(true);
  } catch (err) {
    // 服务端给的说明已经写明是哪一项不合适，原样显示
    formError.value = errorMessage(err, '保存失败，请稍后再试');
  } finally {
    saving.value = false;
  }
}

// ---------- 删除（确认弹窗）----------
const deleting = ref<Upstream | null>(null);

const confirmDelete = computed<ConfirmState | null>(() =>
  deleting.value
    ? {
        title: `删除上游 ${deleting.value.name || deleting.value.id}？`,
        message: '之后对话请求不会再发给它。需要的话可以重新添加。',
        cancelText: '取消',
        confirmText: '删除',
        danger: true,
      }
    : null,
);

async function onSettle(ok: boolean): Promise<void> {
  const upstream = deleting.value;
  deleting.value = null;
  if (!ok || !upstream) return;
  try {
    await deleteUpstream(upstream.id);
    toast(`已删除上游 ${upstream.name || upstream.id}`);
    await load();
  } catch (err) {
    toast(errorMessage(err, '删除失败，请稍后再试'), 'error');
  }
}

onMounted(() => load());
</script>

<template>
  <main class="flex-1 w-full max-w-6xl mx-auto px-4 sm:px-6 pt-6 sm:pt-10 pb-12">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-slate-900">上游</h1>
        <p class="mt-1.5 text-[13px] leading-6 text-slate-500 max-w-[46em]">
          接入网关的 AI 服务。在这里添加、修改、删除，改完立即生效，不用重启网关。
          这里的状态和模型列表都是打开页面时向上游实时获取的。
        </p>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <button type="button" class="btn btn-secondary" :disabled="loading" @click="load(true)">
          {{ loading ? '刷新中…' : '全部重新检测' }}
        </button>
        <button type="button" class="btn btn-primary" @click="openAdd">添加上游</button>
      </div>
    </div>

    <div class="panel overflow-hidden divide-y divide-slate-100 mt-5">
      <p v-if="loading && !upstreams.length" class="p-6 text-sm text-slate-500" aria-busy="true">正在读取上游…</p>

      <div v-else-if="error && !upstreams.length" class="p-8 text-center">
        <p class="text-sm text-red-700">上游读取失败：{{ error }}</p>
        <button type="button" class="btn btn-secondary mt-4" @click="load()">重试</button>
      </div>

      <template v-else-if="upstreams.length">
        <UpstreamCard
          v-for="u in upstreams"
          :key="u.id"
          :upstream="u"
          :refresh-seq="refreshSeq"
          @edit="openEdit(u)"
          @remove="deleting = u"
        />
      </template>

      <div v-else class="p-6 sm:p-8">
        <h2 class="text-[15px] font-semibold text-slate-900">还没有上游</h2>
        <p class="mt-1.5 text-[13px] leading-6 text-slate-600 max-w-[46em]">
          点「添加上游」接入一个 AI 服务，添加之后马上就能通过网关调用它的模型。
        </p>
        <p class="mt-1.5 text-[13px] leading-6 text-slate-600 max-w-[46em]">
          网关跑在容器里时注意：<code class="font-mono text-slate-700">127.0.0.1</code> 指的是容器自己，连不到宿主机上的 Ollama，
          地址要写 <code class="font-mono text-slate-700">http://host.docker.internal:11434</code>。
        </p>
        <button type="button" class="btn btn-primary mt-4" @click="openAdd">添加上游</button>
      </div>
    </div>

    <!-- 添加、修改上游 -->
    <FormDialog
      :open="dialogOpen"
      :title="dialogTitle"
      submit-text="保存"
      :busy="saving"
      :error="formError"
      @cancel="dialogOpen = false"
      @clear="formError = ''"
      @submit="submitDialog"
    >
      <div>
        <label for="upstream-id" class="field-label">标识</label>
        <input
          id="upstream-id"
          v-model="form.id"
          class="field font-mono"
          placeholder="local-ollama"
          autocomplete="off"
          autocapitalize="off"
          spellcheck="false"
          :disabled="editing !== null"
        />
        <p class="field-hint">
          在网关里用它指代这个上游：字母、数字、. _ -，以字母或数字开头，最长 64 个字符。
          <template v-if="editing">创建之后不能再改。</template>
          <template v-else>之后的配置会用它引用这个上游，定下来之后不要再改。</template>
        </p>
      </div>
      <div>
        <label for="upstream-name" class="field-label">名称<span class="ml-1 font-normal text-slate-400">可不填</span></label>
        <input id="upstream-name" v-model="form.name" class="field" placeholder="本机 Ollama" />
      </div>
      <div>
        <label for="upstream-type" class="field-label">类型</label>
        <select id="upstream-type" v-model="form.type" class="field">
          <option v-for="t in typeOptions" :key="t.value" :value="t.value">{{ t.label }}</option>
        </select>
        <p class="field-hint">决定网关怎么和它通信。目前支持 Ollama 一种。</p>
      </div>
      <div>
        <label for="upstream-url" class="field-label">地址</label>
        <input
          id="upstream-url"
          v-model="form.baseUrl"
          class="field font-mono"
          :placeholder="urlPlaceholder"
          autocomplete="off"
          autocapitalize="off"
          spellcheck="false"
        />
        <p class="field-hint">
          上游的根地址，结尾不要带 <code class="font-mono text-slate-600">/api</code>。
        </p>
      </div>
    </FormDialog>

    <ConfirmDialog :state="confirmDelete" @settle="onSettle" />
    <ToastStack :toasts="toasts" />
  </main>
</template>
