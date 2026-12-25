<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import {
  fetchRules,
  fetchTransformRecords,
  previewTransform,
  setFamilyModels,
  setRuleOverride,
} from '@/api/rules';
import FormDialog from '@/components/FormDialog.vue';
import RoleList from '@/components/RoleList.vue';
import ToastStack from '@/components/ToastStack.vue';
import { useToasts } from '@/composables/useToasts';
import type { ModelFamily, TransformPreview, TransformRecord, TransformRule } from '@/types/rules';
import { errorMessage } from '@/utils/error';
import { joinList, splitList } from '@/utils/list';

const { toasts, toast } = useToasts();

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

// 在控制台里对一条规则的改写，拼成一句话
function overrideNote(rule: TransformRule): string {
  const parts: string[] = [];
  if (!rule.enabled) parts.push('已关闭');
  if (rule.models.length) parts.push(`追加 ${rule.models.join('、')}`);
  if (rule.except.length) parts.push(`排除 ${rule.except.join('、')}`);
  return parts.join('，');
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
    error.value = errorMessage(err, '加载失败');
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
    recordsError.value = errorMessage(err, '加载失败');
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
    previewError.value = errorMessage(err, '转换失败');
  } finally {
    previewing.value = false;
  }
}

// pickModel 换一个模型再转换一次，用来对比不同家族的处理
function pickModel(name: string): void {
  model.value = name;
  void runPreview();
}

// ---- 在控制台里改规则 ----

// 正在开关的规则。保存期间各个开关都不能点：连点两下会发出去两个互相覆盖的请求
const toggling = ref('');

// toggleRule 开关一条规则。追加、排除的模型照旧带上去（请求体是完整的覆盖，不是只改一项）
async function toggleRule(rule: TransformRule): Promise<void> {
  if (toggling.value) return;
  toggling.value = rule.id;
  try {
    replaceRule(await setRuleOverride(rule.id, { disabled: rule.enabled, models: rule.models, except: rule.except }));
    toast(rule.enabled ? `已关闭「${rule.title}」，立即生效` : `已启用「${rule.title}」，立即生效`);
    await runPreview();
  } catch (err) {
    toast(errorMessage(err, '保存失败，请稍后再试'), 'error');
  } finally {
    toggling.value = '';
  }
}

function replaceRule(updated: TransformRule): void {
  rules.value = rules.value.map((rule) => (rule.id === updated.id ? updated : rule));
}

// 调整一条规则对哪些模型生效
const scopeOpen = ref(false);
const scopeRule = ref<TransformRule | null>(null);
const scopeModels = ref('');
const scopeExcept = ref('');
const scopeSaving = ref(false);
const scopeError = ref('');

function openScope(rule: TransformRule): void {
  scopeRule.value = rule;
  scopeModels.value = joinList(rule.models);
  scopeExcept.value = joinList(rule.except);
  scopeError.value = '';
  scopeOpen.value = true;
}

// saveScope 保存对生效范围的调整；reset 为 true 时恢复默认（两项都清空）
async function saveScope(reset: boolean): Promise<void> {
  const rule = scopeRule.value;
  if (!rule || scopeSaving.value) return;
  scopeSaving.value = true;
  scopeError.value = '';
  try {
    const updated = await setRuleOverride(rule.id, {
      disabled: !rule.enabled,
      models: reset ? [] : splitList(scopeModels.value),
      except: reset ? [] : splitList(scopeExcept.value),
    });
    replaceRule(updated);
    scopeOpen.value = false;
    toast(reset ? `「${rule.title}」已恢复默认，立即生效` : `「${rule.title}」的生效范围已保存，立即生效`);
    await runPreview();
  } catch (err) {
    scopeError.value = errorMessage(err, '保存失败，请稍后再试');
  } finally {
    scopeSaving.value = false;
  }
}

// 把自己的模型归到某个家族名下
const familyOpen = ref(false);
const editingFamily = ref<ModelFamily | null>(null);
const familyModels = ref('');
const familySaving = ref(false);
const familyError = ref('');

function openFamily(family: ModelFamily): void {
  editingFamily.value = family;
  familyModels.value = joinList(family.custom);
  familyError.value = '';
  familyOpen.value = true;
}

async function saveFamily(): Promise<void> {
  const family = editingFamily.value;
  if (!family || familySaving.value) return;
  familySaving.value = true;
  familyError.value = '';
  try {
    // 一个都不给等于恢复默认
    const models = splitList(familyModels.value);
    const updated = await setFamilyModels(family.id, models);
    families.value = families.value.map((item) => (item.id === updated.id ? updated : item));
    familyOpen.value = false;
    toast(models.length ? `已把 ${models.length} 项归到「${family.title}」，立即生效` : `「${family.title}」已恢复默认，立即生效`);
    await runPreview();
  } catch (err) {
    familyError.value = errorMessage(err, '保存失败，请稍后再试');
  } finally {
    familySaving.value = false;
  }
}

onMounted(load);
</script>

<template>
  <main class="flex-1 w-full max-w-6xl mx-auto px-4 sm:px-6 pt-6 sm:pt-10 pb-12 space-y-8">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-slate-900">转换规则</h1>
        <p class="mt-1.5 text-[13px] leading-6 text-slate-500 max-w-[52em]">
          对话请求在发给上游之前会先经过这些规则，规则按模型家族划定生效范围。在这里可以关闭规则、调整它对哪些模型生效，
          也可以把自己的模型归到某个家族里。改完立即生效，不用重启网关。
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
          模型名是路由名时，按这条路由排在第一位的那个目标转换。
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
                <div v-if="preview.route" class="grid grid-cols-[4rem_minmax(0,1fr)] gap-x-3">
                  <dt class="text-slate-500">路由</dt>
                  <dd class="min-w-0 break-words">
                    命中路由 <code class="font-mono text-slate-900">{{ preview.route }}</code>
                    <span class="text-slate-500">，按上游那边的 <code class="font-mono text-slate-700">{{ preview.model }}</code> 转换<template v-if="preview.routeTargets">（这条路由有 {{ preview.routeTargets }} 个目标，只看排在第一位的那个）</template></span>
                  </dd>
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
                    <div class="min-w-0 flex-1 text-[13px] leading-6 text-slate-800">
                      <!-- 工具结果前面标出是哪个工具的；带工具调用的消息可以没有正文，这时不写「（空）」 -->
                      <span v-if="item.tool_name" class="mr-1.5 font-mono text-xs text-orange-700">{{ item.tool_name }}</span>
                      <span class="whitespace-pre-wrap break-words">{{ item.content || (item.tool_calls?.length ? '' : '（空）') }}</span>
                      <div v-for="(call, j) in item.tool_calls" :key="j" class="font-mono text-xs leading-5 text-slate-600 break-all">
                        <span class="text-orange-700">调用工具</span> {{ call.name }}<span class="text-slate-500"> {{ call.arguments }}</span>
                      </div>
                    </div>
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
                  <h3 class="text-[15px] font-semibold text-slate-900" :class="{ 'text-slate-500': !rule.enabled }">{{ rule.title }}</h3>
                  <code class="font-mono text-xs text-slate-500">{{ rule.id }}</code>
                </div>
                <p class="mt-2 text-sm leading-6 text-slate-700">{{ rule.description }}</p>
                <p class="mt-1 text-[13px] leading-6 text-slate-500">
                  <span class="font-medium text-slate-600">为什么：</span>{{ rule.why }}
                </p>
              </div>

              <div class="self-center md:w-64">
                <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 text-[13px] leading-6 md:grid-cols-1 md:gap-y-2">
                  <dt class="text-slate-500">生效范围</dt>
                  <dd class="break-words text-slate-900">
                    <template v-if="rule.families.length">
                      <span v-for="(id, i) in rule.families" :key="id">{{ i ? '、' : '' }}{{ familyTitle(id) }}</span>
                    </template>
                    <template v-else>全部模型</template>
                  </dd>
                  <template v-if="rule.configured">
                    <dt class="text-slate-500">改写</dt>
                    <dd class="break-words text-slate-900">{{ overrideNote(rule) }}</dd>
                  </template>
                  <dt class="text-slate-500">命中</dt>
                  <dd class="text-slate-900">启动以来改动了 {{ rule.hits }} 个请求</dd>
                </dl>

                <!-- 开关和「调整范围」：改完立即生效 -->
                <div class="mt-3 flex flex-wrap items-center justify-between gap-x-4 gap-y-2 border-t border-slate-100 pt-3">
                  <button
                    type="button"
                    role="switch"
                    :aria-checked="rule.enabled"
                    :aria-label="`启用「${rule.title}」`"
                    :disabled="toggling !== ''"
                    class="inline-flex items-center gap-2 text-[13px] text-slate-700 disabled:opacity-50"
                    @click="toggleRule(rule)"
                  >
                    <span
                      class="relative inline-flex h-5 w-9 shrink-0 items-center rounded-full transition-colors"
                      :class="rule.enabled ? 'bg-brand' : 'bg-slate-300'"
                      aria-hidden="true"
                    >
                      <span
                        class="inline-block h-4 w-4 rounded-full bg-white shadow transform transition-transform"
                        :class="rule.enabled ? 'translate-x-[18px]' : 'translate-x-0.5'"
                      ></span>
                    </span>
                    <span>{{ rule.enabled ? '启用中' : '已关闭' }}</span>
                  </button>
                  <button type="button" class="btn btn-secondary" @click="openScope(rule)">调整范围</button>
                </div>
              </div>
            </div>
          </li>
        </ul>
      </section>

      <!-- 模型家族 -->
      <section aria-labelledby="families-title">
        <h2 id="families-title" class="text-lg font-semibold tracking-tight text-slate-900">模型家族</h2>
        <p class="mt-1 text-[13px] leading-6 text-slate-500 max-w-[52em]">
          规则按模型家族划定生效范围。家族从模型名认出来，不分大小写，Ollama 的标签不算在内；认不出的模型只用对全部模型生效的规则，
          也可以在下面手动归到某个家族里。每一家的要求都对照了模型对话模板的原文，模板更新后这里可能过时。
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
              <div class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1.5 text-slate-600">
                <template v-if="family.custom.length">
                  <span>归到这个家族的模型：</span>
                  <code v-for="pattern in family.custom" :key="pattern" class="rounded-md bg-slate-100 px-1.5 py-0.5 font-mono text-xs text-slate-800 break-all">{{ pattern }}</code>
                </template>
                <button
                  type="button"
                  class="text-xs font-medium text-brand hover:text-brand-hover transition-colors"
                  @click="openFamily(family)"
                >{{ family.custom.length ? '修改' : '把自己的模型归进来' }}</button>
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
              发向上游的每次尝试一条，最新的在前：经路由转发并换过目标时，一次请求会有好几条，失败的那条带着原因。
              只保留最近 200 条，存在内存里，网关重启后清空；只记结构，不记消息内容。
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
            <!-- 同一次请求经路由转发时会有好几条记录（每个试过的目标一条），所以标识里带上序号 -->
            <li
              v-for="(record, index) in records"
              :key="`${record.requestId}-${index}`"
              class="grid grid-cols-1 md:grid-cols-[minmax(0,1fr)_minmax(0,1.3fr)] gap-x-8 gap-y-2 px-5 sm:px-6 py-3.5"
            >
              <div class="min-w-0 text-[13px] leading-6">
                <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5">
                  <!-- 经路由转发时请求的模型名和上游那边的不同：两个都写出来 -->
                  <template v-if="record.route">
                    <code class="font-mono text-slate-900 break-all">{{ record.requestedModel }}</code>
                    <span class="text-slate-400" aria-hidden="true">→</span>
                  </template>
                  <code class="font-mono text-slate-900 break-all">{{ record.model }}</code>
                  <span v-if="record.family" class="chip bg-slate-100 text-slate-600">{{ familyTitle(record.family) }}</span>
                  <span v-if="record.error" class="chip bg-red-50 text-red-700 ring-1 ring-inset ring-red-200">失败</span>
                </div>
                <div class="mt-0.5 flex flex-wrap items-center gap-x-3 text-xs text-slate-500">
                  <span>{{ formatClock(record.time) }}</span>
                  <span v-if="record.upstream">上游 {{ record.upstream }}</span>
                  <span v-if="record.route">路由 {{ record.route }}</span>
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
                <!-- 失败的尝试（比如换了目标的那一次）写明原因，这时它改动了什么不重要 -->
                <p v-if="record.error" class="mt-1 text-red-700 break-words">没有成功：{{ record.error }}</p>
                <p v-else-if="record.changes.length" class="mt-1 text-slate-600 break-words">
                  <span v-for="(change, i) in record.changes" :key="i">{{ i ? '；' : '' }}{{ change.detail }}</span>
                </p>
                <p v-else class="mt-1 text-slate-400">没有改动</p>
              </div>
            </li>
          </ul>
        </div>
      </section>

      <!-- 调整一条规则对哪些模型生效 -->
      <FormDialog
        :open="scopeOpen"
        :title="`调整「${scopeRule?.title ?? ''}」的生效范围`"
        submit-text="保存"
        :busy="scopeSaving"
        :error="scopeError"
        @cancel="scopeOpen = false"
        @clear="scopeError = ''"
        @submit="saveScope(false)"
      >
        <div>
          <label for="scope-models" class="field-label">也应用到这些模型</label>
          <textarea
            id="scope-models"
            v-model="scopeModels"
            class="field font-mono text-[12.5px] leading-5"
            rows="3"
            spellcheck="false"
            :placeholder="'my-own-model\nacme-chat*'"
          ></textarea>
          <p class="field-hint">规则原本范围之外的模型，写在这里也应用它。</p>
        </div>
        <div>
          <label for="scope-except" class="field-label">不应用到这些模型</label>
          <textarea
            id="scope-except"
            v-model="scopeExcept"
            class="field font-mono text-[12.5px] leading-5"
            rows="3"
            spellcheck="false"
            placeholder="acme-chat-v1"
          ></textarea>
          <p class="field-hint">优先于上面一项：写在两边的模型不应用这条规则。</p>
        </div>
        <p class="field-hint">
          每行一项，也可以用逗号或空格分隔；<code class="font-mono text-slate-600">*</code> 匹配任意一段字符，不分大小写。
          两项都清空再保存，等于恢复默认。
        </p>
        <template #actions>
          <button v-if="scopeRule?.configured" type="button" class="btn btn-ghost-danger" :disabled="scopeSaving" @click="saveScope(true)">
            恢复默认
          </button>
        </template>
      </FormDialog>

      <!-- 把自己的模型归到某个家族名下 -->
      <FormDialog
        :open="familyOpen"
        :title="`归到「${editingFamily?.title ?? ''}」名下的模型`"
        submit-text="保存"
        :busy="familySaving"
        :error="familyError"
        @cancel="familyOpen = false"
        @clear="familyError = ''"
        @submit="saveFamily"
      >
        <p class="text-[13px] leading-6 text-slate-600">
          自己微调的模型，或者从名字认不出家族的模型，写在这里就按这个家族的规则处理。从模型名本来就认得出的不用写。
        </p>
        <div>
          <label for="family-models" class="field-label">模型</label>
          <textarea
            id="family-models"
            v-model="familyModels"
            class="field font-mono text-[12.5px] leading-5"
            rows="4"
            spellcheck="false"
            :placeholder="'my-qwen-ft*\nacme-chat'"
          ></textarea>
          <p class="field-hint">
            每行一项，也可以用逗号或空格分隔；<code class="font-mono text-slate-600">*</code> 匹配任意一段字符，不分大小写。
            全部清空再保存，等于恢复默认。
          </p>
        </div>
      </FormDialog>
    </template>

    <ToastStack :toasts="toasts" />
  </main>
</template>
