<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { fetchRules, fetchTransformRecords, previewTransform } from '@/api/rules';
import RoleList from '@/components/RoleList.vue';
import type { ModelFamily, TransformPreview, TransformRecord, TransformRule } from '@/types/rules';

const rules = ref<TransformRule[]>([]);
const families = ref<ModelFamily[]>([]);
const records = ref<TransformRecord[]>([]);
const loading = ref(true);
const error = ref('');
const recordsLoading = ref(false);
const recordsError = ref('');

// 识不出家族时用来举例的模型名
const UNKNOWN_MODEL = 'my-own-model';

// ---- 试一试 ----
// 默认的样例把两条规则都照顾到：system 不在第一位，末尾还有两条连续的 user 消息
const SAMPLE_MESSAGES = [
  { role: 'user', content: '你好' },
  { role: 'system', content: '你是一个简洁的助手，回答要短。' },
  { role: 'user', content: '用一句话介绍你自己' },
  { role: 'user', content: '再讲一个笑话' },
];
const model = ref('qwen2.5:7b');
// 「换成某个家族的示例」下拉框选中的值；在输入框里手改模型名时清空，免得下拉框还停在上一项
const picked = ref('');
const messagesText = ref(JSON.stringify(SAMPLE_MESSAGES, null, 2));
const previewing = ref(false);
const previewError = ref('');
const preview = ref<TransformPreview | null>(null);

const ruleById = computed(() => new Map(rules.value.map((rule) => [rule.id, rule])));
const familyById = computed(() => new Map(families.value.map((family) => [family.id, family])));

function ruleTitle(id: string): string {
  return ruleById.value.get(id)?.title ?? id;
}

function familyTitle(id: string): string {
  return familyById.value.get(id)?.title ?? id;
}

// 配置对一条规则的改写，拼成一句话
function configNote(rule: TransformRule): string {
  const parts: string[] = [];
  if (!rule.enabled) parts.push('已关闭');
  if (rule.models.length) parts.push(`追加 ${rule.models.join('、')}`);
  if (rule.except.length) parts.push(`排除 ${rule.except.join('、')}`);
  return parts.join('，');
}

function message(err: unknown): string {
  return err instanceof Error && err.message ? err.message : '加载失败';
}

// 记录列表里只显示时分秒：都是最近的请求，日期用不上
function formatClock(iso: string): string {
  const date = new Date(iso);
  return Number.isNaN(date.getTime()) ? iso : date.toLocaleTimeString('zh-CN', { hour12: false });
}

async function load(): Promise<void> {
  loading.value = true;
  error.value = '';
  try {
    const got = await fetchRules();
    rules.value = got.rules;
    families.value = got.families;
  } catch (err) {
    error.value = message(err);
  } finally {
    loading.value = false;
  }
  // 规则的说明到位之后再出结果，命中的规则才显示得出名称
  await Promise.all([runPreview(), loadRecords()]);
}

async function loadRecords(): Promise<void> {
  recordsLoading.value = true;
  recordsError.value = '';
  try {
    records.value = (await fetchTransformRecords()).records;
  } catch (err) {
    recordsError.value = message(err);
  } finally {
    recordsLoading.value = false;
  }
}

// runPreview 把样例发给服务端转换一次
async function runPreview(): Promise<void> {
  const name = model.value.trim();
  if (!name) {
    previewError.value = '请填写模型名';
    return;
  }
  let body: unknown;
  try {
    body = JSON.parse(messagesText.value);
  } catch {
    previewError.value = '消息不是合法的 JSON';
    return;
  }
  previewing.value = true;
  previewError.value = '';
  try {
    preview.value = await previewTransform({ model: name, messages: body });
  } catch (err) {
    // 服务端的错误信息已经说明了是哪一步失败（比如哪个参数有问题），原样显示
    previewError.value = message(err);
  } finally {
    previewing.value = false;
  }
}

// pickModel 换一个模型再转换一次，用来对比不同家族的处理
function pickModel(name: string): void {
  model.value = name;
  void runPreview();
}

onMounted(load);
</script>

<template>
  <main class="flex-1 w-full max-w-6xl mx-auto px-4 sm:px-6 pt-6 sm:pt-10 pb-12 space-y-8">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-slate-900">转换规则</h1>
        <p class="mt-1.5 text-[13px] leading-6 text-slate-500 max-w-[52em]">
          对话请求在发给上游之前会先经过这些规则，规则按模型家族划定生效范围。关闭规则、给自己的模型划定范围，在
          <code class="font-mono text-slate-700">config.yaml</code> 的 <code class="font-mono text-slate-700">transform</code> 里配置，修改后重启网关生效。
        </p>
      </div>
      <button type="button" class="btn btn-secondary" :disabled="loading" @click="load">{{ loading ? '刷新中…' : '刷新' }}</button>
    </div>

    <div v-if="error && !rules.length" class="panel p-8 text-center">
      <p class="text-sm text-red-700">转换规则读取失败：{{ error }}</p>
      <button type="button" class="btn btn-secondary mt-4" @click="load">重试</button>
    </div>

    <template v-else>
      <!-- 试一试：换不同的模型家族，看同一段对话被怎么处理 -->
      <section aria-labelledby="preview-title">
        <h2 id="preview-title" class="text-lg font-semibold tracking-tight text-slate-900">试一试</h2>
        <p class="mt-1 text-[13px] leading-6 text-slate-500 max-w-[52em]">
          拿一个对话请求，看它发出去之前会被怎么转换。不会调用上游，也不留转换记录。
        </p>
        <div class="panel mt-4 grid grid-cols-1 lg:grid-cols-2">
          <form class="p-5 sm:p-6 space-y-4 border-b lg:border-b-0 lg:border-r border-slate-100" @submit.prevent="runPreview">
            <div>
              <label class="field-label" for="preview-model">模型</label>
              <div class="flex flex-wrap items-center gap-2">
                <input
                  id="preview-model"
                  v-model="model"
                  class="field min-w-0 flex-1"
                  autocomplete="off"
                  spellcheck="false"
                  @input="picked = ''"
                />
                <select
                  v-model="picked"
                  class="field sm:w-auto"
                  aria-label="换成某个模型家族的示例"
                  @change="pickModel(($event.target as HTMLSelectElement).value)"
                >
                  <option value="" disabled>换成某个家族的示例…</option>
                  <option v-for="family in families" :key="family.id" :value="family.examples[0]">
                    {{ family.title }}（{{ family.examples[0] }}）
                  </option>
                  <option :value="UNKNOWN_MODEL">认不出的模型</option>
                </select>
              </div>
              <p class="field-hint">模型名可以随便写。从上面的列表里换一个家族，对比同一段对话的处理有什么不同。</p>
            </div>
            <div>
              <label class="field-label" for="preview-messages">消息（OpenAI 格式的 messages）</label>
              <textarea
                id="preview-messages"
                v-model="messagesText"
                class="field font-mono text-[12.5px] leading-5"
                rows="10"
                spellcheck="false"
              ></textarea>
            </div>
            <p v-if="previewError" class="text-[13px] leading-6 text-red-700">{{ previewError }}</p>
            <button type="submit" class="btn btn-primary" :disabled="previewing">{{ previewing ? '转换中…' : '转换' }}</button>
          </form>

          <div class="p-5 sm:p-6" aria-live="polite">
            <p v-if="previewing && !preview" class="text-sm text-slate-500" aria-busy="true">正在转换…</p>
            <p v-else-if="!preview" class="text-sm leading-6 text-slate-500">
              选一个模型，点「转换」。换不同的模型家族，看同一段对话被怎么处理。
            </p>
            <template v-else>
              <dl class="space-y-3 text-sm leading-6">
                <div class="grid grid-cols-[4rem_minmax(0,1fr)] gap-x-3">
                  <dt class="text-slate-500">模型家族</dt>
                  <dd class="min-w-0">
                    <template v-if="preview.family">
                      <span class="font-medium text-slate-900">{{ familyTitle(preview.family) }}</span>
                      <code class="ml-1.5 font-mono text-xs text-slate-500">{{ ' ' + preview.family }}</code>
                    </template>
                    <template v-else>
                      <span class="font-medium text-slate-900">没有识别出</span>
                      <span class="text-slate-500">，只有对全部模型生效的规则会用到它身上</span>
                    </template>
                  </dd>
                </div>
                <div v-if="preview.upstream" class="grid grid-cols-[4rem_minmax(0,1fr)] gap-x-3">
                  <dt class="text-slate-500">上游</dt>
                  <dd class="font-mono text-slate-900">{{ preview.upstream }}</dd>
                </div>
                <div class="grid grid-cols-[4rem_minmax(0,1fr)] gap-x-3">
                  <dt class="text-slate-500">结构</dt>
                  <dd class="min-w-0 space-y-1.5">
                    <div class="flex items-start gap-2">
                      <span class="w-7 shrink-0 text-xs leading-6 text-slate-400">之前</span>
                      <RoleList :roles="preview.before" />
                    </div>
                    <div class="flex items-start gap-2">
                      <span class="w-7 shrink-0 text-xs leading-6 text-slate-400">之后</span>
                      <RoleList :roles="preview.after" />
                    </div>
                  </dd>
                </div>
              </dl>

              <div class="mt-4 border-t border-slate-100 pt-4">
                <h3 class="text-xs font-medium text-slate-500">命中的规则</h3>
                <ul v-if="preview.changes.length" class="mt-2 space-y-1.5">
                  <li v-for="(change, i) in preview.changes" :key="i" class="text-[13px] leading-6">
                    <span class="font-medium text-slate-900">{{ ruleTitle(change.rule) }}</span>
                    <span class="text-slate-600">：{{ change.detail }}</span>
                  </li>
                </ul>
                <p v-else class="mt-2 text-[13px] leading-6 text-slate-500">没有改动，请求原样发给上游。</p>
              </div>

              <div class="mt-4 border-t border-slate-100 pt-4">
                <h3 class="text-xs font-medium text-slate-500">转换之后的消息</h3>
                <ol class="mt-2 max-h-72 space-y-2 overflow-y-auto">
                  <li v-for="(item, i) in preview.messages" :key="i" class="flex items-start gap-2.5">
                    <RoleList :roles="item.role" />
                    <span class="min-w-0 flex-1 text-[13px] leading-6 text-slate-800 whitespace-pre-wrap break-words">{{ item.content || '（空）' }}</span>
                  </li>
                </ol>
              </div>
            </template>
          </div>
        </div>
      </section>

      <!-- 规则库 -->
      <section aria-labelledby="rules-title">
        <div class="flex flex-wrap items-baseline justify-between gap-2">
          <h2 id="rules-title" class="text-lg font-semibold tracking-tight text-slate-900">规则库</h2>
          <p class="text-xs text-slate-500">按这里的顺序依次应用</p>
        </div>
        <ul class="panel mt-4 divide-y divide-slate-100">
          <li v-for="(rule, index) in rules" :key="rule.id" class="p-5 sm:p-6">
            <div class="grid grid-cols-1 md:grid-cols-[minmax(0,1fr)_auto] gap-x-8 gap-y-3">
              <div class="min-w-0">
                <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
                  <span class="step-no" aria-hidden="true">{{ index + 1 }}</span>
                  <h3 class="text-[15px] font-semibold text-slate-900">{{ rule.title }}</h3>
                  <code class="font-mono text-xs text-slate-500">{{ rule.id }}</code>
                  <span
                    class="inline-flex items-center gap-1.5 text-xs font-medium"
                    :class="rule.enabled ? 'text-emerald-700' : 'text-slate-500'"
                  >
                    <span class="w-2 h-2 rounded-full" :class="rule.enabled ? 'bg-emerald-500' : 'bg-slate-400'" aria-hidden="true"></span>
                    {{ rule.enabled ? '启用' : '已关闭' }}
                  </span>
                </div>
                <p class="mt-2 text-sm leading-6 text-slate-700">{{ rule.description }}</p>
                <p class="mt-1 text-[13px] leading-6 text-slate-500">
                  <span class="font-medium text-slate-600">为什么：</span>{{ rule.why }}
                </p>
              </div>

              <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 self-center text-[13px] leading-6 md:w-64 md:grid-cols-1 md:gap-y-2">
                <dt class="text-slate-500">生效范围</dt>
                <dd class="break-words text-slate-900">
                  <template v-if="rule.families.length">
                    <span v-for="(id, i) in rule.families" :key="id">{{ i ? '、' : '' }}{{ familyTitle(id) }}</span>
                  </template>
                  <template v-else>全部模型</template>
                </dd>
                <template v-if="rule.configured">
                  <dt class="text-slate-500">配置</dt>
                  <dd class="break-words text-slate-900">{{ configNote(rule) }}</dd>
                </template>
                <dt class="text-slate-500">命中</dt>
                <dd class="text-slate-900">启动以来改动了 {{ rule.hits }} 个请求</dd>
              </dl>
            </div>
          </li>
        </ul>
      </section>

      <!-- 模型家族 -->
      <section aria-labelledby="families-title">
        <h2 id="families-title" class="text-lg font-semibold tracking-tight text-slate-900">模型家族</h2>
        <p class="mt-1 text-[13px] leading-6 text-slate-500 max-w-[52em]">
          规则按模型家族划定生效范围。家族从模型名认出来，不分大小写，Ollama 的标签不算在内；认不出的模型只用对全部模型生效的规则。
          每一家的要求都对照了模型对话模板的原文，模板更新后这里可能过时。
        </p>
        <ul class="panel mt-4 divide-y divide-slate-100">
          <li
            v-for="family in families"
            :key="family.id"
            class="grid grid-cols-1 md:grid-cols-[8rem_minmax(0,1fr)] gap-x-8 gap-y-1 px-5 sm:px-6 py-4"
          >
            <div class="min-w-0">
              <h3 class="text-[15px] font-semibold text-slate-900">{{ family.title }}</h3>
              <code class="font-mono text-xs text-slate-500">{{ family.id }}</code>
            </div>
            <div class="min-w-0 max-w-[64em] text-[13px] leading-6">
              <p class="text-slate-700">{{ family.note }}</p>
              <!-- 示例模型名写成一行、用间隔点分开：名字比较长，做成一个个的小标签会排不下 -->
              <p class="mt-1 break-words text-slate-600">
                <span class="text-slate-500">示例：</span><!--
                --><span v-for="(example, i) in family.examples" :key="example"><code class="font-mono text-slate-800">{{ example }}</code>{{ i < family.examples.length - 1 ? ' · ' : '' }}</span>
              </p>
              <p class="mt-1 text-slate-600">
                用到的规则：
                <template v-if="family.rules.length">
                  <span v-for="(id, i) in family.rules" :key="id">{{ i ? '、' : '' }}{{ ruleTitle(id) }}</span>
                </template>
                <template v-else>没有</template>
              </p>
              <div v-if="family.custom.length" class="mt-1 flex flex-wrap items-center gap-1.5 text-slate-600">
                <span>配置里归到这个家族的模型：</span>
                <code v-for="pattern in family.custom" :key="pattern" class="rounded-md bg-slate-100 px-1.5 py-0.5 font-mono text-xs text-slate-800 break-all">{{ pattern }}</code>
              </div>
              <p class="mt-1 text-slate-400">依据：{{ family.source }}</p>
            </div>
          </li>
        </ul>
      </section>

      <!-- 最近的转换 -->
      <section aria-labelledby="records-title">
        <div class="flex flex-wrap items-start justify-between gap-3">
          <div>
            <h2 id="records-title" class="text-lg font-semibold tracking-tight text-slate-900">最近的转换</h2>
            <p class="mt-1 text-xs leading-5 text-slate-500 max-w-[48em]">
              每个对话请求一条，最新的在前。只保留最近 200 条，存在内存里，网关重启后清空；只记结构，不记消息内容。
            </p>
          </div>
          <button type="button" class="btn btn-secondary" :disabled="recordsLoading" @click="loadRecords">
            {{ recordsLoading ? '刷新中…' : '刷新' }}
          </button>
        </div>
        <div class="panel mt-4 overflow-hidden">
          <p v-if="recordsError" class="p-6 text-sm leading-6 text-red-700">转换记录读取失败：{{ recordsError }}</p>
          <p v-else-if="!records.length" class="p-6 text-sm text-slate-500">还没有对话请求经过网关。</p>
          <ul v-else class="divide-y divide-slate-100">
            <li
              v-for="record in records"
              :key="record.requestId"
              class="grid grid-cols-1 md:grid-cols-[minmax(0,1fr)_minmax(0,1.3fr)] gap-x-8 gap-y-2 px-5 sm:px-6 py-3.5"
            >
              <div class="min-w-0 text-[13px] leading-6">
                <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5">
                  <code class="font-mono text-slate-900 break-all">{{ record.model }}</code>
                  <span v-if="record.family" class="chip bg-slate-100 text-slate-600">{{ familyTitle(record.family) }}</span>
                </div>
                <div class="mt-0.5 flex flex-wrap items-center gap-x-3 text-xs text-slate-500">
                  <span>{{ formatClock(record.time) }}</span>
                  <span v-if="record.upstream">上游 {{ record.upstream }}</span>
                  <code class="font-mono break-all">{{ record.requestId }}</code>
                </div>
              </div>
              <div class="min-w-0 text-[13px] leading-6">
                <div class="flex flex-wrap items-center gap-2">
                  <RoleList :roles="record.before" />
                  <svg class="w-3.5 h-3.5 shrink-0 text-slate-400" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
                    <path d="M3 8h10m-4-4 4 4-4 4" stroke-linecap="round" stroke-linejoin="round" />
                  </svg>
                  <RoleList :roles="record.after" />
                </div>
                <p v-if="record.changes.length" class="mt-1 text-slate-600 break-words">
                  <span v-for="(change, i) in record.changes" :key="i">{{ i ? '；' : '' }}{{ change.detail }}</span>
                </p>
                <p v-else class="mt-1 text-slate-400">没有改动</p>
              </div>
            </li>
          </ul>
        </div>
      </section>
    </template>
  </main>
</template>
