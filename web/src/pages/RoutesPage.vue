<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { RouterLink } from 'vue-router';
import { createRoute, deleteRoute, fetchRoutes, lookupRoute, updateRoute } from '@/api/route';
import { fetchUpstreams } from '@/api/upstream';
import ConfirmDialog from '@/components/ConfirmDialog.vue';
import type { ConfirmState } from '@/components/ConfirmDialog.vue';
import FormDialog from '@/components/FormDialog.vue';
import RouteTargetList from '@/components/RouteTargetList.vue';
import ToastStack from '@/components/ToastStack.vue';
import { useToasts } from '@/composables/useToasts';
import type { Route, RouteLookup, RouteTargetInput } from '@/types/route';
import type { Upstream } from '@/types/upstream';
import { errorMessage } from '@/utils/error';
import { formatShare, formatTime } from '@/utils/format';
import { upstreamName } from '@/utils/upstream';

const { toasts, toast } = useToasts();

/** 服务端对写法的上限 */
const MAX_NAME_LEN = 200;
const MAX_TARGETS = 20;
const MAX_WEIGHT = 1000;

// ---------- 列表 ----------
const routes = ref<Route[]>([]);
// 路由的目标是用上游的标识写的，显示名称要到上游列表里查；添加、修改时的下拉框也用它
const upstreams = ref<Upstream[]>([]);
const loading = ref(true);
const error = ref('');

async function load(): Promise<void> {
  loading.value = true;
  error.value = '';
  try {
    const [got, ups] = await Promise.all([fetchRoutes(), fetchUpstreams()]);
    routes.value = got;
    upstreams.value = ups;
  } catch (err) {
    error.value = errorMessage(err, '加载失败');
  } finally {
    loading.value = false;
  }
}

// ---------- 查一查 ----------
const lookupModel = ref('');
const looking = ref(false);
const lookupError = ref('');
const lookupResult = ref<RouteLookup | null>(null);

// 查到的路由在列表里的那一条：从结果直接去修改它
const lookedUpRoute = computed(() => {
  const name = lookupResult.value?.route?.name;
  return name ? (routes.value.find((route) => route.name === name) ?? null) : null;
});

// runLookup 问服务端：用这个模型名来的请求会交给谁
async function runLookup(): Promise<void> {
  const model = lookupModel.value.trim();
  if (!model) {
    lookupError.value = '请填写模型名';
    return;
  }
  looking.value = true;
  lookupError.value = '';
  try {
    lookupResult.value = await lookupRoute(model);
  } catch (err) {
    lookupError.value = errorMessage(err, '查询失败，请稍后再试');
  } finally {
    looking.value = false;
  }
}

// reload 在路由变了之后重新读列表。之前查过的话再查一次，让结果跟着变
async function reload(): Promise<void> {
  await load();
  if (lookupResult.value) void runLookup();
}

// ---------- 添加、修改（弹窗）----------
interface TargetForm {
  upstream: string;
  model: string;
  // 权重用字符串存：输入到一半时它可能还不是整数（空着，或者只有个负号）
  weight: string;
}

const editing = ref<Route | null>(null);
const dialogOpen = ref(false);
const formName = ref('');
const targets = ref<TargetForm[]>([]);
const saving = ref(false);
const formError = ref('');

const dialogTitle = computed(() => (editing.value ? `修改路由 ${editing.value.name}` : '添加路由'));

// 上游下拉框的选项。表单里有一个不在上游列表里的标识时（列表没取全），原样列出来，不悄悄把它换掉
const upstreamOptions = computed(() => {
  const options = upstreams.value.map((u) => ({ id: u.id, label: u.name ? `${u.name}（${u.id}）` : u.id }));
  const known = new Set(options.map((o) => o.id));
  for (const target of targets.value) {
    if (target.upstream && !known.has(target.upstream)) {
      options.push({ id: target.upstream, label: target.upstream });
    }
  }
  return options;
});

// newTarget 是表单里新加的一行。默认选一个别的行还没用过的上游，省得每次都从第一项开始选
function newTarget(): TargetForm {
  const used = new Set(targets.value.map((t) => t.upstream));
  const free = upstreams.value.find((u) => !used.has(u.id));
  return { upstream: free ? free.id : '', model: '', weight: '1' };
}

// 权重应当是 0 到上限之间的整数；不是时返回 null
function parseWeight(text: string): number | null {
  const trimmed = text.trim();
  const value = Number(trimmed);
  return trimmed !== '' && Number.isInteger(value) && value >= 0 && value <= MAX_WEIGHT ? value : null;
}

// 按表单里现在的权重算出来每个目标分到的比例，和 targets 一一对应。权重还不合法的行先按 0 算
const formShares = computed(() => {
  const weights = targets.value.map((t) => parseWeight(t.weight) ?? 0);
  const total = weights.reduce((sum, w) => sum + w, 0);
  return weights.map((w) => (total > 0 ? w / total : 0));
});

function weightHint(index: number): string {
  const target = targets.value[index];
  if (!target || parseWeight(target.weight) === null) return '';
  const share = formShares.value[index];
  return share > 0 ? `约 ${formatShare(share)} 的请求` : '只做备用';
}

function openAdd(): void {
  editing.value = null;
  formName.value = '';
  targets.value = [];
  formError.value = '';
  dialogOpen.value = true;
  addTarget();
}

function openEdit(route: Route): void {
  editing.value = route;
  formName.value = route.name;
  targets.value = route.targets.map((t) => ({ upstream: t.upstream, model: t.model, weight: String(t.weight) }));
  formError.value = '';
  dialogOpen.value = true;
}

function addTarget(): void {
  if (targets.value.length >= MAX_TARGETS) return;
  targets.value = [...targets.value, newTarget()];
  formError.value = '';
}

function removeTarget(index: number): void {
  targets.value = targets.value.filter((_, i) => i !== index);
  formError.value = '';
}

// submitDialog 保存表单。名字的写法、目标是否重复、上游存不存在由服务端检查，它给的说明更准确；这里只拦明显的问题
async function submitDialog(): Promise<void> {
  if (saving.value) return;
  const name = formName.value.trim();
  const rows = targets.value;
  if (!name) {
    formError.value = '请填写模型名';
    return;
  }
  if ([...name].length > MAX_NAME_LEN) {
    formError.value = `模型名最长 ${MAX_NAME_LEN} 个字符`;
    return;
  }
  if (!rows.length) {
    formError.value = '至少要有一个目标';
    return;
  }
  const weights: number[] = [];
  for (let i = 0; i < rows.length; i++) {
    if (!rows[i].upstream) {
      formError.value = `第 ${i + 1} 个目标还没有选上游`;
      return;
    }
    const weight = parseWeight(rows[i].weight);
    if (weight === null) {
      formError.value = `第 ${i + 1} 个目标的权重应是 0 到 ${MAX_WEIGHT} 之间的整数`;
      return;
    }
    weights.push(weight);
  }
  if (!weights.some((w) => w > 0)) {
    formError.value = '至少要有一个目标的权重大于 0：全是 0 的话，这条路由就没有正常分担请求的目标了';
    return;
  }

  const input: RouteTargetInput[] = rows.map((t, i) => ({ upstream: t.upstream, model: t.model.trim(), weight: weights[i] }));
  saving.value = true;
  formError.value = '';
  try {
    if (editing.value) {
      await updateRoute(editing.value.name, input);
      toast(`已修改路由 ${name}，立即生效`);
    } else {
      await createRoute({ name, targets: input });
      toast(`已添加路由 ${name}，用它发来的请求现在就按它走`);
    }
    dialogOpen.value = false;
    await reload();
  } catch (err) {
    // 服务端给的说明已经写明是哪一项不合适，原样显示
    formError.value = errorMessage(err, '保存失败，请稍后再试');
  } finally {
    saving.value = false;
  }
}

// ---------- 删除（确认弹窗）----------
const deleting = ref<Route | null>(null);

const confirmDelete = computed<ConfirmState | null>(() =>
  deleting.value
    ? {
        title: `删除路由 ${deleting.value.name}？`,
        message: `之后用「${deleting.value.name}」来的请求不再经过这条路由，改为按模型名直接找上游；上游里没有同名的模型时，请求会失败。`,
        cancelText: '取消',
        confirmText: '删除',
        danger: true,
      }
    : null,
);

async function onSettle(ok: boolean): Promise<void> {
  const route = deleting.value;
  deleting.value = null;
  if (!ok || !route) return;
  try {
    await deleteRoute(route.name);
    toast(`已删除路由 ${route.name}`);
    await reload();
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
        <h1 class="text-lg font-semibold tracking-tight text-slate-900">路由</h1>
        <p class="mt-1.5 text-[13px] leading-6 text-slate-500 max-w-[52em]">
          给调用方一个固定的模型名，把它指到上游那边的模型上。一条路由可以有多个目标：有权重的按权重分担请求，
          权重为 0 的只做备用；排在前面的目标在开工之前出了错（连不上、返回错误），就换下一个。
          添加、修改、删除都立即生效，不用重启网关。
        </p>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <button type="button" class="btn btn-secondary" :disabled="loading" @click="load">
          {{ loading ? '刷新中…' : '刷新' }}
        </button>
        <button type="button" class="btn btn-primary" :disabled="!upstreams.length" @click="openAdd">添加路由</button>
      </div>
    </div>

    <div v-if="error && !routes.length" class="panel p-8 text-center">
      <p class="text-sm text-red-700">路由读取失败：{{ error }}</p>
      <button type="button" class="btn btn-secondary mt-4" @click="load">重试</button>
    </div>

    <template v-else>
      <!-- 查一查：一个模型名的请求会交给谁 -->
      <section aria-labelledby="lookup-title">
        <h2 id="lookup-title" class="text-lg font-semibold tracking-tight text-slate-900">查一查</h2>
        <p class="mt-1 text-[13px] leading-6 text-slate-500 max-w-[52em]">
          输入调用方会用的模型名，看带着它来的请求会交给谁。
        </p>
        <form class="panel mt-4 p-5 sm:p-6" @submit.prevent="runLookup">
          <div class="flex flex-col sm:flex-row gap-2">
            <label class="sr-only" for="lookup-model">模型名</label>
            <input
              id="lookup-model"
              v-model="lookupModel"
              class="field font-mono"
              placeholder="如：chat、qwen2.5:7b"
              autocomplete="off"
              autocapitalize="off"
              spellcheck="false"
            />
            <button type="submit" class="btn btn-primary sm:w-28 shrink-0" :disabled="looking">
              {{ looking ? '查询中…' : '查一查' }}
            </button>
          </div>

          <p v-if="looking" class="mt-3 text-[13px] leading-6 text-slate-500" aria-busy="true">正在查询…</p>
          <p v-else-if="lookupError" class="mt-3 text-[13px] leading-6 text-red-700" role="alert">{{ lookupError }}</p>
          <div v-else-if="lookupResult" class="mt-4 border-t border-slate-100 pt-4" aria-live="polite">
            <template v-if="lookupResult.via === 'route' && lookupResult.route">
              <p class="text-[13px] leading-6 text-slate-700">
                请求 <code class="font-mono text-slate-900">{{ lookupResult.model }}</code> 会经过路由
                <code class="font-mono text-slate-900">{{ lookupResult.route.name }}</code>，先试其中一个目标（比例见下），
                它在开工之前出了错再换下一个。
              </p>
              <RouteTargetList
                class="mt-3"
                :name="lookupResult.route.name"
                :targets="lookupResult.route.targets"
                :upstreams="upstreams"
              />
              <button v-if="lookedUpRoute" type="button" class="btn btn-secondary mt-4" @click="openEdit(lookedUpRoute)">
                修改这条路由
              </button>
            </template>
            <template v-else-if="lookupResult.via === 'upstream'">
              <p class="text-[13px] leading-6 text-slate-700">
                请求 <code class="font-mono text-slate-900">{{ lookupResult.model }}</code> 没有命中路由，按模型名直接交给上游
                <span class="font-medium text-slate-900">{{ upstreamName(upstreams, lookupResult.upstream ?? '') }}</span>。
              </p>
              <p class="mt-1 text-[13px] leading-6 text-slate-500">
                要换一个名字、把请求分给几个上游，或者上游出了错换一个，给它建一条路由。
              </p>
            </template>
            <p v-else class="text-[13px] leading-6 text-red-700">
              请求 <code class="font-mono text-slate-900">{{ lookupResult.model }}</code> 哪里都去不了：{{ lookupResult.error }}
            </p>
          </div>
        </form>
      </section>

      <!-- 全部路由 -->
      <section aria-labelledby="routes-title">
        <h2 id="routes-title" class="text-lg font-semibold tracking-tight text-slate-900">全部路由</h2>
        <p class="mt-1 text-xs leading-5 text-slate-500 max-w-[48em]">
          横条是各个目标先被选中的比例，标「备用」的只在有权重的目标都失败之后才会用到。
        </p>
        <div class="panel mt-4 overflow-hidden">
          <p v-if="loading && !routes.length" class="p-6 text-sm text-slate-500" aria-busy="true">正在读取路由…</p>

          <div v-else-if="!routes.length" class="p-6 sm:p-8">
            <h3 class="text-[15px] font-semibold text-slate-900">还没有路由</h3>
            <p class="mt-1.5 text-[13px] leading-6 text-slate-600 max-w-[46em]">
              没有命中路由的模型名，网关按原来的办法直接找上游：只有一个上游时原样交给它，有多个时找第一个有这个模型的上游。
            </p>
            <p class="mt-1.5 text-[13px] leading-6 text-slate-600 max-w-[46em]">
              建一条路由，可以给模型换一个固定的名字、把请求分给几个上游，或者在上游出错时换一个。
            </p>
            <button v-if="upstreams.length" type="button" class="btn btn-primary mt-4" @click="openAdd">添加路由</button>
            <p v-else class="mt-4 text-[13px] leading-6 text-slate-600">
              路由的目标要指向一个上游。<RouterLink to="/upstreams" class="font-medium text-brand hover:text-brand-hover transition-colors">先去添加一个上游</RouterLink>，再回来建路由。
            </p>
          </div>

          <ul v-else class="divide-y divide-slate-100">
            <li
              v-for="route in routes"
              :key="route.name"
              class="grid grid-cols-1 md:grid-cols-[minmax(0,1fr)_auto] gap-x-6 gap-y-3 px-5 sm:px-6 py-4"
            >
              <div class="min-w-0">
                <div class="flex flex-wrap items-baseline gap-x-3 gap-y-0.5">
                  <code class="break-all font-mono text-sm font-medium text-slate-900">{{ route.name }}</code>
                  <span class="text-xs text-slate-500">{{ route.targets.length }} 个目标 · 修改于 {{ formatTime(route.updatedAt) }}</span>
                </div>
                <RouteTargetList class="mt-2.5" :name="route.name" :targets="route.targets" :upstreams="upstreams" />
              </div>
              <div class="flex items-center gap-2 md:justify-end">
                <button type="button" class="btn btn-secondary" @click="openEdit(route)">修改</button>
                <button type="button" class="btn btn-ghost-danger" @click="deleting = route">删除</button>
              </div>
            </li>
          </ul>
        </div>
      </section>

      <!-- 添加、修改路由 -->
      <FormDialog
        :open="dialogOpen"
        :title="dialogTitle"
        submit-text="保存"
        wide
        :busy="saving"
        :error="formError"
        @cancel="dialogOpen = false"
        @clear="formError = ''"
        @submit="submitDialog"
      >
        <div>
          <label for="route-name" class="field-label">模型名</label>
          <input
            id="route-name"
            v-model="formName"
            class="field font-mono"
            placeholder="如：chat"
            autocomplete="off"
            autocapitalize="off"
            spellcheck="false"
            :disabled="editing !== null"
          />
          <p class="field-hint">
            调用方在请求的 <code class="font-mono text-slate-600">model</code> 里写的就是它。字母、数字、. _ : / -，以字母或数字开头，
            最长 {{ MAX_NAME_LEN }} 个字符。<template v-if="editing">它是这条路由的标识，不能再改。</template>
            <template v-else>和上游里已有的模型同名也可以：请求这个名字时走的是路由。</template>
          </p>
        </div>

        <fieldset class="min-w-0">
          <legend class="field-label">目标</legend>
          <ul class="space-y-3">
            <li v-for="(target, i) in targets" :key="i" class="rounded-lg border border-slate-200/90 p-3 sm:p-3.5">
              <!-- 窄屏上上游、模型各占一行，权重和「去掉」并排 -->
              <div class="grid grid-cols-2 items-end gap-x-3 gap-y-3 sm:grid-cols-[minmax(0,1.1fr)_minmax(0,1.3fr)_5rem_auto]">
                <div class="min-w-0 col-span-2 sm:col-span-1">
                  <label class="field-label" :for="`target-upstream-${i}`">上游</label>
                  <select :id="`target-upstream-${i}`" v-model="target.upstream" class="field">
                    <option v-if="!target.upstream" value="" disabled>选择一个上游</option>
                    <option v-for="option in upstreamOptions" :key="option.id" :value="option.id">{{ option.label }}</option>
                  </select>
                </div>
                <div class="min-w-0 col-span-2 sm:col-span-1">
                  <label class="field-label" :for="`target-model-${i}`">
                    上游模型<span class="ml-1 font-normal text-slate-400">可不填</span>
                  </label>
                  <input
                    :id="`target-model-${i}`"
                    v-model="target.model"
                    class="field font-mono"
                    placeholder="和模型名相同"
                    autocomplete="off"
                    autocapitalize="off"
                    spellcheck="false"
                  />
                </div>
                <div>
                  <label class="field-label" :for="`target-weight-${i}`">权重</label>
                  <input :id="`target-weight-${i}`" v-model="target.weight" class="field tabular-nums" inputmode="numeric" />
                </div>
                <button
                  type="button"
                  class="btn btn-ghost-danger h-9 w-9 !px-0 justify-self-end"
                  :aria-label="`去掉第 ${i + 1} 个目标`"
                  title="去掉这个目标"
                  @click="removeTarget(i)"
                >
                  <svg class="w-4 h-4" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
                    <path d="m4 4 8 8M12 4l-8 8" stroke-linecap="round" />
                  </svg>
                </button>
              </div>
              <p v-if="weightHint(i)" class="mt-2 text-xs leading-5 text-slate-500">按现在的权重，这个目标{{ weightHint(i) }}</p>
            </li>
          </ul>
          <div class="mt-3 flex flex-wrap items-center gap-x-3 gap-y-2">
            <button type="button" class="btn btn-secondary" :disabled="targets.length >= MAX_TARGETS" @click="addTarget">添加目标</button>
            <span class="text-xs text-slate-500">最多 {{ MAX_TARGETS }} 个</span>
          </div>
          <p class="field-hint">
            有权重的目标按权重分担请求，取值 0 到 {{ MAX_WEIGHT }}；填 0 的只做备用，有权重的目标都失败了才轮到它。
            排在前面的目标在开工之前出了错，就换下一个。
          </p>
        </fieldset>
      </FormDialog>
    </template>

    <ConfirmDialog :state="confirmDelete" @settle="onSettle" />
    <ToastStack :toasts="toasts" />
  </main>
</template>
