<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { RouterLink } from 'vue-router';
import { fetchSystemInfo } from '@/api/system';
import AppIcon from '@/components/AppIcon.vue';
import HomeMascots from '@/components/mascots/HomeMascots.vue';
import { useSession } from '@/composables/useSession';
import type { SystemInfo } from '@/types/system';
import { formatTime, formatUptime } from '@/utils/format';
import { TOP_NAV } from '@/utils/nav';

// loginEnabled 为 false 表示网关里还没有任何登录账号
const { loginEnabled } = useSession();
const info = ref<SystemInfo | null>(null);
const loading = ref(true);
const error = ref('');

// 各功能模块：已经能用的标「已实现」，其余点进去是占位页
const modules = TOP_NAV.filter((item) => item.key !== 'overview');

async function load(): Promise<void> {
  loading.value = true;
  error.value = '';
  try {
    info.value = await fetchSystemInfo();
  } catch (err) {
    error.value = err instanceof Error && err.message ? err.message : '加载失败';
  } finally {
    loading.value = false;
  }
}

// 拿到系统信息之后，一个密钥都没有就提示。加载中和加载失败时不提示，免得闪出一条不属实警告
const apiKeysMissing = computed(() => info.value !== null && info.value.apiKeys === 0);

// 能拿到这份信息就说明网关在正常应答
const rows = computed(() => {
  if (!info.value) return [];
  return [
    { label: '运行状态', value: '在线', online: true },
    { label: '版本', value: info.value.version },
    { label: '监听地址', value: info.value.addr },
    { label: '对话接口', value: 'POST /v1/chat/completions' },
    { label: 'Anthropic 对话接口', value: 'POST /v1/messages' },
    { label: '文本补全接口', value: 'POST /v1/completions' },
    { label: 'Responses 接口', value: 'POST /v1/responses' },
    { label: '向量接口', value: 'POST /v1/embeddings' },
    { label: '重排接口', value: 'POST /v1/rerank' },
    { label: '音频接口', value: 'POST /v1/audio/speech、/v1/audio/transcriptions、/v1/audio/translations' },
    { label: 'Ollama 写法的接口', value: 'POST /api/chat、/api/generate、/api/embed、/api/show；GET /api/tags、/api/version、/api/ps' },
    { label: '调用密钥', value: info.value.apiKeys > 0 ? `已配置 ${info.value.apiKeys} 个` : '未配置' },
    { label: '启动时间', value: formatTime(info.value.startedAt) },
    { label: '已运行', value: formatUptime(info.value.uptimeSeconds) },
    { label: '日志级别', value: info.value.logLevel },
    { label: 'Go 版本', value: info.value.goVersion },
  ];
});

onMounted(load);
</script>

<template>
  <main class="flex-1 w-full max-w-6xl mx-auto px-4 sm:px-6 pt-6 sm:pt-10 pb-12 space-y-10">
    <!-- 还没有登录账号、没有调用密钥时各提醒一句：能访问到网关的人都能管理它、调用上游的模型。点进去就能配上 -->
    <div v-if="loginEnabled === false || apiKeysMissing" class="space-y-3">
      <div
        v-if="loginEnabled === false"
        class="rounded-lg border border-amber-200/80 bg-amber-50 px-3.5 py-2.5 text-[13px] leading-6 text-amber-800"
        role="status"
      >
        <span class="font-medium">还没有登录账号，控制台不需要登录。</span>任何能访问到这个页面的人都能管理网关，只在本机或可信的内网里这样用。
        <RouterLink to="/accounts" class="font-medium underline underline-offset-2 hover:text-amber-900">创建第一个账号</RouterLink>
        需要网关启动日志里的设置码，创建之后就要登录了。
      </div>
      <div
        v-if="apiKeysMissing"
        class="rounded-lg border border-amber-200/80 bg-amber-50 px-3.5 py-2.5 text-[13px] leading-6 text-amber-800"
        role="status"
      >
        <span class="font-medium">调用模型的接口没有鉴权。</span>还没有调用密钥，任何能访问到网关端口的人都能通过它调用上游的模型，
        只在本机或可信的内网里这样用。在
        <RouterLink to="/keys" class="font-medium underline underline-offset-2 hover:text-amber-900">调用密钥</RouterLink>
        页创建一个，立即生效。
      </div>
    </div>

    <!-- 顶部：名称与一句话介绍 -->
    <section class="grid grid-cols-1 lg:grid-cols-12 gap-6 lg:gap-10 items-center">
      <div class="lg:col-span-7">
        <div class="flex flex-wrap items-center gap-x-3 gap-y-2">
          <h1 class="text-[30px] sm:text-[36px] leading-[1.25] font-semibold tracking-tight text-slate-900">das-schnappi</h1>
          <span v-if="info" class="hidden sm:inline-flex text-xs font-mono text-slate-500 bg-slate-200/70 px-2 py-0.5 rounded-md">{{ info.version }}</span>
        </div>
        <p class="mt-3.5 text-[15px] leading-7 text-slate-600 max-w-[32em]">
          AI 网关：所有 AI 调用的统一入口。在这里接入上游服务、管理调用密钥，查看路由与消息体转换规则。
        </p>
      </div>
      <div class="lg:col-span-5">
        <div class="w-full max-w-[420px] mx-auto lg:max-w-none">
          <HomeMascots />
        </div>
      </div>
    </section>

    <!-- 运行信息：来自 GET /api/v1/system/info -->
    <section aria-labelledby="runtime-title">
      <div class="flex items-center justify-between gap-3">
        <h2 id="runtime-title" class="text-lg font-semibold tracking-tight text-slate-900">运行信息</h2>
        <button type="button" class="btn btn-secondary" :disabled="loading" @click="load">{{ loading ? '加载中…' : '刷新' }}</button>
      </div>
      <div class="panel mt-4 overflow-hidden">
        <p v-if="loading" class="p-6 text-sm text-slate-500" aria-busy="true">正在获取网关状态…</p>
        <div v-else-if="error" class="p-8 text-center">
          <p class="text-sm text-red-700">网关状态获取失败：{{ error }}</p>
          <button type="button" class="btn btn-secondary mt-4" @click="load">重试</button>
        </div>
        <dl v-else-if="rows.length" class="divide-y divide-slate-100">
          <div
            v-for="row in rows"
            :key="row.label"
            class="grid grid-cols-1 sm:grid-cols-[8rem_minmax(0,1fr)] gap-x-6 gap-y-1 px-5 sm:px-6 py-3.5"
          >
            <dt class="text-[13px] text-slate-500 sm:leading-6">{{ row.label }}</dt>
            <dd class="text-sm text-slate-900 break-all">
              <span v-if="row.online" class="inline-flex items-center gap-1.5 text-emerald-700 font-medium">
                <span class="relative flex w-2 h-2">
                  <span class="pulse-dot absolute inline-flex w-full h-full rounded-full bg-emerald-500"></span>
                  <span class="relative inline-flex w-2 h-2 rounded-full bg-emerald-500"></span>
                </span>
                {{ row.value }}
              </span>
              <template v-else>{{ row.value }}</template>
            </dd>
          </div>
        </dl>
      </div>
    </section>

    <!-- 功能模块 -->
    <section aria-labelledby="modules-title">
      <h2 id="modules-title" class="text-lg font-semibold tracking-tight text-slate-900">功能模块</h2>
      <div class="panel overflow-hidden divide-y divide-slate-100 mt-4">
        <RouterLink
          v-for="m in modules"
          :key="m.key"
          :to="m.to"
          class="block p-5 sm:p-6 hover:bg-slate-50/70 transition-colors"
        >
          <div class="grid grid-cols-1 md:grid-cols-[minmax(0,1fr)_auto] gap-x-6 gap-y-4">
            <div class="flex items-start gap-4 min-w-0">
              <span class="cap-icon bg-brand-soft text-brand">
                <AppIcon :name="m.icon" size-class="w-[22px] h-[22px]" />
              </span>
              <div class="min-w-0">
                <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
                  <h3 class="text-[15px] font-semibold text-slate-900">{{ m.label }}</h3>
                  <span
                    class="inline-flex items-center gap-1.5 text-xs font-medium"
                    :class="m.pending ? 'text-amber-700' : 'text-emerald-700'"
                  >
                    <span class="w-2 h-2 rounded-full" :class="m.pending ? 'bg-amber-500' : 'bg-emerald-500'" aria-hidden="true"></span>
                    {{ m.pending ? '尚未实现' : '已实现' }}
                  </span>
                </div>
                <p v-if="m.description" class="mt-1 text-[13.5px] leading-6 text-slate-600">{{ m.description }}</p>
              </div>
            </div>

            <div class="flex items-center md:justify-end md:self-center text-slate-400">
              <svg class="w-4 h-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="m9 6 6 6-6 6" />
              </svg>
            </div>
          </div>
        </RouterLink>
      </div>
    </section>
  </main>
</template>
