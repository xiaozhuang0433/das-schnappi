<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue';
import { fetchUpstreamModels, fetchUpstreamStatus } from '@/api/upstream';
import AppIcon from '@/components/AppIcon.vue';
import type { Upstream, UpstreamModel, UpstreamStatus } from '@/types/upstream';
import { formatBytes, formatTime } from '@/utils/format';

const props = defineProps<{
  upstream: Upstream;
  /** 每次变化都重新探测一次 */
  refreshSeq: number;
}>();

// 修改、删除由页面统一处理（要开弹窗、改完重新读列表），卡片只报告是哪一个
const emit = defineEmits<{
  edit: [];
  remove: [];
}>();

/** 上游类型的显示名；没有登记的类型原样显示类型名 */
const TYPE_LABELS: Record<string, string> = { ollama: 'Ollama' };

// ---------- 连通性 ----------
const status = ref<UpstreamStatus | null>(null);
const checking = ref(false);
// 探测序号：连续检测了多次时，只采用最后一次的结果
let checkSeq = 0;

async function check(): Promise<void> {
  const seq = ++checkSeq;
  checking.value = true;
  let result: UpstreamStatus;
  try {
    result = await fetchUpstreamStatus(props.upstream.id);
  } catch (err) {
    result = { status: 'down', latencyMs: 0, detail: err instanceof Error && err.message ? err.message : '探测失败' };
  }
  if (seq !== checkSeq) return;
  status.value = result;
  checking.value = false;
}

const typeLabel = computed(() => TYPE_LABELS[props.upstream.type] ?? props.upstream.type);
const title = computed(() => props.upstream.name || props.upstream.id);
const isUp = computed(() => status.value?.status === 'up');
const statusTone = computed(() => (!status.value ? 'text-slate-500' : isUp.value ? 'text-emerald-700' : 'text-red-700'));
const dotTone = computed(() => (!status.value ? 'bg-slate-300' : isUp.value ? 'bg-emerald-500' : 'bg-red-500'));
const statusText = computed(() => {
  if (!status.value) return '检测中…';
  if (!isUp.value) return '不可用';
  const ms = Math.round(status.value.latencyMs);
  return ms < 1 ? '在线 · 不到 1 ms' : `在线 · ${ms} ms`;
});

// ---------- 模型列表 ----------
const showModels = ref(false);
const models = ref<UpstreamModel[] | null>(null);
const modelsLoading = ref(false);
const modelsError = ref('');

async function loadModels(): Promise<void> {
  modelsLoading.value = true;
  modelsError.value = '';
  try {
    models.value = await fetchUpstreamModels(props.upstream.id);
  } catch (err) {
    modelsError.value = err instanceof Error && err.message ? err.message : '加载失败';
  } finally {
    modelsLoading.value = false;
  }
}

function toggleModels(): void {
  showModels.value = !showModels.value;
  // 第一次展开（或上次失败后再次展开）时才去拉模型列表
  if (showModels.value && models.value === null) void loadModels();
}

/** 窄屏上模型的一行属性说明：把已有的属性用「·」连起来 */
function metaOf(m: UpstreamModel): string {
  return [m.family, m.parameterSize, m.quantization, formatBytes(m.sizeBytes), m.modifiedAt ? formatTime(m.modifiedAt) : '']
    .filter(Boolean)
    .join(' · ');
}

onMounted(check);

watch(() => props.refreshSeq, check);
</script>

<template>
  <article class="p-5 sm:p-6">
    <div class="grid grid-cols-1 md:grid-cols-[minmax(0,1fr)_auto] gap-x-6 gap-y-4">
      <div class="flex items-start gap-4 min-w-0">
        <span class="cap-icon bg-brand-soft text-brand">
          <AppIcon name="upstream" size-class="w-[22px] h-[22px]" />
        </span>
        <div class="min-w-0">
          <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
            <h3 class="text-[15px] font-semibold text-slate-900">{{ title }}</h3>
            <span class="chip bg-slate-100 text-slate-600">{{ typeLabel }}</span>
            <span class="inline-flex items-center gap-1.5 text-xs font-medium" :class="statusTone">
              <span class="w-2 h-2 rounded-full" :class="[dotTone, { 'animate-pulse': checking }]" aria-hidden="true"></span>
              {{ statusText }}
            </span>
            <span v-if="isUp && status?.version" class="text-xs font-mono text-slate-500">v{{ status.version }}</span>
          </div>
          <div class="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-xs text-slate-500">
            <span class="font-mono">{{ upstream.id }}</span>
            <span class="font-mono break-all">{{ upstream.baseUrl }}</span>
          </div>
          <!-- 连不上时把原因原样显示出来，方便对照着改配置 -->
          <p v-if="status?.detail" class="mt-2 text-[13px] leading-6 text-red-700 break-words">{{ status.detail }}</p>
        </div>
      </div>

      <!-- 操作分两行放在右边（窄屏时在信息下面）：四个按钮排成一行会把左边的信息挤得太窄 -->
      <div class="flex flex-col items-stretch gap-2 md:self-center">
        <div class="flex flex-wrap items-center gap-2 md:justify-end">
          <button type="button" class="btn btn-secondary" :disabled="checking" @click="check">
            {{ checking ? '检测中…' : '重新检测' }}
          </button>
          <button type="button" class="btn btn-secondary" :aria-expanded="showModels" @click="toggleModels">
            {{ showModels ? '收起模型' : '查看模型' }}
          </button>
        </div>
        <div class="flex flex-wrap items-center gap-2 md:justify-end">
          <button type="button" class="btn btn-secondary" @click="emit('edit')">编辑</button>
          <button type="button" class="btn btn-ghost-danger" @click="emit('remove')">删除</button>
        </div>
      </div>
    </div>

    <section v-if="showModels" class="mt-5 border-t border-slate-100 pt-5" :aria-label="`${title} 的模型`">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h4 class="text-[13px] font-semibold text-slate-700">
          模型<span v-if="models" class="ml-1.5 font-normal text-slate-400">{{ models.length }} 个</span>
        </h4>
        <button
          v-if="models"
          type="button"
          class="text-xs font-medium text-brand hover:text-brand-hover transition-colors disabled:opacity-50"
          :disabled="modelsLoading"
          @click="loadModels"
        >{{ modelsLoading ? '刷新中…' : '刷新' }}</button>
      </div>

      <p v-if="modelsLoading && !models" class="mt-3 text-[13px] text-slate-500" aria-busy="true">正在向上游获取模型列表…</p>

      <div v-else-if="modelsError && !models" class="mt-3">
        <!-- 服务端的错误信息已经说明了是哪一步失败，原样显示 -->
        <p class="text-[13px] leading-6 text-red-700 break-words">{{ modelsError }}</p>
        <button type="button" class="btn btn-secondary mt-3" @click="loadModels">重试</button>
      </div>

      <p v-else-if="models && !models.length" class="mt-3 text-[13px] text-slate-500">
        这个上游还没有模型。<template v-if="upstream.type === 'ollama'">在它所在的机器上执行 <code class="font-mono text-slate-700">ollama pull &lt;模型名&gt;</code> 可以下载一个。</template>
      </p>

      <template v-else-if="models">
        <!-- 窄屏：每个模型一块，名字在上、属性在下，不用横向滑动 -->
        <ul class="mt-1 sm:hidden">
          <li v-for="m in models" :key="m.id" class="py-2.5 border-b border-slate-100 last:border-0">
            <div class="font-mono text-[13px] text-slate-900 break-all">{{ m.id }}</div>
            <div v-if="metaOf(m)" class="mt-1 text-xs leading-5 text-slate-500">{{ metaOf(m) }}</div>
          </li>
        </ul>

        <!-- 宽屏：表格 -->
        <div class="mt-2 hidden sm:block overflow-x-auto">
          <table class="w-full text-[13px] text-slate-700">
            <thead>
              <tr class="border-b border-slate-200">
                <th scope="col" class="py-2 pr-4 text-left text-xs font-medium text-slate-500 whitespace-nowrap">模型</th>
                <th scope="col" class="py-2 pr-4 text-left text-xs font-medium text-slate-500 whitespace-nowrap">家族</th>
                <th scope="col" class="py-2 pr-4 text-left text-xs font-medium text-slate-500 whitespace-nowrap">参数规模</th>
                <th scope="col" class="py-2 pr-4 text-left text-xs font-medium text-slate-500 whitespace-nowrap">量化</th>
                <th scope="col" class="py-2 pr-4 text-left text-xs font-medium text-slate-500 whitespace-nowrap">大小</th>
                <th scope="col" class="py-2 text-left text-xs font-medium text-slate-500 whitespace-nowrap">修改时间</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="m in models" :key="m.id" class="border-b border-slate-100 last:border-0">
                <td class="py-2 pr-4 font-mono text-slate-900">{{ m.id }}</td>
                <td class="py-2 pr-4">{{ m.family || '—' }}</td>
                <td class="py-2 pr-4">{{ m.parameterSize || '—' }}</td>
                <td class="py-2 pr-4">{{ m.quantization || '—' }}</td>
                <td class="py-2 pr-4 whitespace-nowrap">{{ formatBytes(m.sizeBytes) }}</td>
                <td class="py-2 text-slate-500 whitespace-nowrap">{{ m.modifiedAt ? formatTime(m.modifiedAt) : '—' }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </template>
    </section>
  </article>
</template>
