<script setup lang="ts">
import { onMounted, ref } from 'vue';
import { fetchUpstreams } from '@/api/upstream';
import UpstreamCard from '@/components/UpstreamCard.vue';
import type { Upstream } from '@/types/upstream';

const upstreams = ref<Upstream[]>([]);
const loading = ref(true);
const error = ref('');
// 每次加一，页面上每个上游卡片看到变化就会重新探测
const refreshSeq = ref(0);

// recheck：重新读取配置之后，让各卡片再探测一次
async function load(recheck = false): Promise<void> {
  loading.value = true;
  error.value = '';
  try {
    upstreams.value = await fetchUpstreams();
    if (recheck) refreshSeq.value++;
  } catch (err) {
    error.value = err instanceof Error && err.message ? err.message : '加载失败';
  } finally {
    loading.value = false;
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
          上游在 <code class="font-mono text-slate-700">config.yaml</code> 的 <code class="font-mono text-slate-700">upstreams</code> 里配置，修改后重启网关生效。
          这里的状态和模型列表都是打开页面时向上游实时获取的。
        </p>
      </div>
      <button type="button" class="btn btn-secondary" :disabled="loading" @click="load(true)">
        {{ loading ? '刷新中…' : '全部重新检测' }}
      </button>
    </div>

    <div class="panel overflow-hidden divide-y divide-slate-100 mt-5">
      <p v-if="loading && !upstreams.length" class="p-6 text-sm text-slate-500" aria-busy="true">正在读取上游配置…</p>

      <div v-else-if="error && !upstreams.length" class="p-8 text-center">
        <p class="text-sm text-red-700">上游配置读取失败：{{ error }}</p>
        <button type="button" class="btn btn-secondary mt-4" @click="load()">重试</button>
      </div>

      <template v-else-if="upstreams.length">
        <UpstreamCard v-for="u in upstreams" :key="u.id" :upstream="u" :refresh-seq="refreshSeq" />
      </template>

      <div v-else class="p-6 sm:p-8">
        <h2 class="text-[15px] font-semibold text-slate-900">还没有配置上游</h2>
        <p class="mt-1.5 text-[13px] leading-6 text-slate-600 max-w-[40em]">
          在 <code class="font-mono text-slate-700">config.yaml</code> 里加上一段，然后重启网关。更多说明见仓库根目录的
          <code class="font-mono text-slate-700">config.example.yaml</code>：
        </p>
        <pre class="mt-4 rounded-lg bg-slate-50 border border-slate-200/90 p-4 text-[13px] leading-6 font-mono text-slate-800 overflow-x-auto">upstreams:
  - id: local-ollama
    name: 本机 Ollama
    type: ollama
    baseUrl: http://127.0.0.1:11434</pre>
      </div>
    </div>
  </main>
</template>
