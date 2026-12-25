<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { useRouter } from 'vue-router';
import { createAccount, deleteAccount, fetchAccounts, resetAccountPassword } from '@/api/account';
import ConfirmDialog from '@/components/ConfirmDialog.vue';
import type { ConfirmState } from '@/components/ConfirmDialog.vue';
import FormDialog from '@/components/FormDialog.vue';
import ToastStack from '@/components/ToastStack.vue';
import { ensureSession, changePassword, setup, useSession } from '@/composables/useSession';
import { useToasts } from '@/composables/useToasts';
import type { Account } from '@/types/auth';
import { checkNewCredentials, checkNewPassword, MIN_PASSWORD_LEN } from '@/utils/credentials';
import { errorMessage } from '@/utils/error';
import { formatTime } from '@/utils/format';

// loginEnabled 为 false 表示网关里一个账号都没有：这时页面顶上是「创建第一个账号」的表单
const { user, loginEnabled } = useSession();
const { toasts, toast } = useToasts();
const router = useRouter();

const emptyForm = () => ({ username: '', password: '', confirm: '' });

// ---------- 账号列表 ----------
const accounts = ref<Account[]>([]);
const loading = ref(true);
const loadError = ref('');

async function load(): Promise<void> {
  loading.value = true;
  loadError.value = '';
  try {
    accounts.value = await fetchAccounts();
  } catch (err) {
    loadError.value = errorMessage(err, '加载失败');
  } finally {
    loading.value = false;
  }
}

// ---------- 第一次启动：用设置码创建第一个账号 ----------
const setupForm = ref(emptyForm());
const setupCode = ref('');
const settingUp = ref(false);
const setupError = ref('');

async function submitSetup(): Promise<void> {
  if (settingUp.value) return;
  const username = setupForm.value.username.trim();
  const problem =
    checkNewCredentials(username, setupForm.value.password, setupForm.value.confirm) ||
    (setupCode.value.trim() ? '' : '请输入设置码');
  if (problem) {
    setupError.value = problem;
    return;
  }
  settingUp.value = true;
  setupError.value = '';
  try {
    await setup(username, setupForm.value.password, setupCode.value.trim());
    setupForm.value = emptyForm();
    setupCode.value = '';
    toast(`已创建账号 ${username}，已登录。之后打开控制台需要登录`);
    await load();
  } catch (err) {
    // 服务端给的说明已经写明原因（设置码不对、尝试次数过多等），原样显示
    setupError.value = errorMessage(err, '创建失败，请稍后再试');
  } finally {
    settingUp.value = false;
  }
}

// ---------- 改自己的密码 ----------
const own = ref({ current: '', next: '', confirm: '' });
const changing = ref(false);
const changeError = ref('');

async function submitChange(): Promise<void> {
  if (changing.value) return;
  const problem =
    (own.value.current ? '' : '请输入现在的密码') || checkNewPassword(own.value.next, own.value.confirm);
  if (problem) {
    changeError.value = problem;
    return;
  }
  changing.value = true;
  changeError.value = '';
  try {
    await changePassword(own.value.current, own.value.next);
    own.value = { current: '', next: '', confirm: '' };
    toast('密码已修改，立即生效');
  } catch (err) {
    changeError.value = errorMessage(err, '修改失败，请稍后再试');
  } finally {
    changing.value = false;
  }
}

// ---------- 添加账号、重置密码（弹窗） ----------
const dialog = ref<'add' | 'reset' | ''>('');
/** 重置密码的对象 */
const target = ref<Account | null>(null);
const form = ref(emptyForm());
const saving = ref(false);
const formError = ref('');

const dialogTitle = computed(() =>
  dialog.value === 'add' ? '添加账号' : `重置 ${target.value?.username ?? ''} 的密码`,
);

function openAdd(): void {
  form.value = emptyForm();
  formError.value = '';
  target.value = null;
  dialog.value = 'add';
}

function openReset(account: Account): void {
  form.value = emptyForm();
  formError.value = '';
  target.value = account;
  dialog.value = 'reset';
}

function closeDialog(): void {
  dialog.value = '';
}

async function submitDialog(): Promise<void> {
  if (saving.value) return;
  const username = form.value.username.trim();
  const problem =
    dialog.value === 'add'
      ? checkNewCredentials(username, form.value.password, form.value.confirm)
      : checkNewPassword(form.value.password, form.value.confirm);
  if (problem) {
    formError.value = problem;
    return;
  }
  saving.value = true;
  formError.value = '';
  try {
    if (dialog.value === 'add') {
      await createAccount(username, form.value.password);
      toast(`已添加账号 ${username}，现在就能用它登录`);
      dialog.value = '';
      await load();
    } else if (target.value) {
      await resetAccountPassword(target.value.username, form.value.password);
      toast(`已重置 ${target.value.username} 的密码，立即生效`);
      dialog.value = '';
    }
  } catch (err) {
    formError.value = errorMessage(err, '保存失败，请稍后再试');
  } finally {
    saving.value = false;
  }
}

// ---------- 删除（确认弹窗）----------
const deleting = ref<Account | null>(null);

const confirmDelete = computed<ConfirmState | null>(() =>
  deleting.value
    ? {
        title: `删除账号 ${deleting.value.username}？`,
        message:
          deleting.value.username === user.value
            ? '这是你当前登录的账号，删除后会立即退出登录。这个操作不能撤销。'
            : '这个账号已登录的会话会立即失效，之后不能再用它登录。这个操作不能撤销。',
        cancelText: '取消',
        confirmText: '删除',
        danger: true,
      }
    : null,
);

async function onSettle(ok: boolean): Promise<void> {
  const account = deleting.value;
  deleting.value = null;
  if (!ok || !account) return;
  try {
    await deleteAccount(account.username);
    toast(`已删除账号 ${account.username}`);
    if (account.username === user.value) {
      // 删的是自己：会话已经失效，回到登录页
      await ensureSession();
      await router.replace('/login');
      return;
    }
    await load();
  } catch (err) {
    toast(errorMessage(err, '删除失败，请稍后再试'), 'error');
  }
}

onMounted(() => {
  if (loginEnabled.value) void load();
});
</script>

<template>
  <main class="flex-1 w-full max-w-6xl mx-auto px-4 sm:px-6 pt-6 sm:pt-10 pb-12 space-y-10">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h1 class="text-lg font-semibold tracking-tight text-slate-900">登录账号</h1>
        <p class="mt-1.5 text-[13px] leading-6 text-slate-500 max-w-[46em]">
          登录控制台用的账号。添加、重置密码、删除都立即生效，不用重启网关。
        </p>
      </div>
      <button v-if="loginEnabled" type="button" class="btn btn-primary" @click="openAdd">添加账号</button>
    </div>

    <!-- 第一次启动：网关里还没有任何账号 -->
    <section v-if="loginEnabled === false" aria-labelledby="setup-title" class="panel max-w-[680px] p-6 sm:p-8">
      <h2 id="setup-title" class="text-lg font-semibold tracking-tight text-slate-900">创建第一个登录账号</h2>
      <p class="mt-2 text-[13px] leading-6 text-slate-600">
        网关里还没有任何账号，现在控制台<span class="font-medium text-amber-700">不需要登录</span>：任何能访问到它的人都能管理网关。
        创建第一个账号之后，打开控制台就要登录了。
      </p>

      <form class="mt-6 space-y-4" novalidate @submit.prevent="submitSetup" @input="setupError = ''">
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-4">
          <div>
            <label for="setup-username" class="field-label">账号</label>
            <input
              id="setup-username"
              v-model="setupForm.username"
              class="field"
              autocomplete="username"
              autocapitalize="off"
              spellcheck="false"
            />
            <p class="field-hint">字母、数字、. _ @ -，最长 64 个字符。</p>
          </div>
          <div>
            <label for="setup-code" class="field-label">设置码</label>
            <input
              id="setup-code"
              v-model="setupCode"
              class="field font-mono uppercase tracking-widest"
              placeholder="ABCD-EFGH"
              autocomplete="off"
              autocapitalize="characters"
              spellcheck="false"
            />
          </div>
          <div>
            <label for="setup-password" class="field-label">密码</label>
            <input
              id="setup-password"
              v-model="setupForm.password"
              class="field"
              type="password"
              autocomplete="new-password"
            />
            <p class="field-hint">至少 {{ MIN_PASSWORD_LEN }} 个字符。</p>
          </div>
          <div>
            <label for="setup-confirm" class="field-label">再输入一次密码</label>
            <input
              id="setup-confirm"
              v-model="setupForm.confirm"
              class="field"
              type="password"
              autocomplete="new-password"
            />
          </div>
        </div>
        <p class="text-[13px] leading-6 text-slate-500">
          设置码在网关<span class="font-medium text-slate-700">第一次启动时</span>写进了启动日志（例如
          <code class="font-mono text-slate-700">docker logs schnappi</code>）。有了它，只有管得了这台机器的人才能接管网关。
          不分大小写，横线和空格可有可无。
        </p>
        <p v-if="setupError" class="text-[13px] leading-6 text-red-700" role="alert">{{ setupError }}</p>
        <button type="submit" class="btn btn-primary" :disabled="settingUp">
          {{ settingUp ? '正在创建…' : '创建并登录' }}
        </button>
      </form>

      <p class="mt-6 pt-5 border-t border-slate-100 text-xs leading-6 text-slate-500">
        设置码找不到了？在网关所在的机器上执行
        <code class="font-mono text-slate-700">schnappi user set -username 账号</code>
        可以直接建一个账号，然后重启网关。
      </p>
    </section>

    <template v-else>
      <!-- 全部账号 -->
      <section aria-labelledby="accounts-title">
        <h2 id="accounts-title" class="text-lg font-semibold tracking-tight text-slate-900">全部账号</h2>
        <div class="panel mt-4 overflow-hidden">
          <p v-if="loading" class="p-6 text-sm text-slate-500" aria-busy="true">正在读取账号…</p>

          <div v-else-if="loadError" class="p-8 text-center">
            <p class="text-sm text-red-700">账号读取失败：{{ loadError }}</p>
            <button type="button" class="btn btn-secondary mt-4" @click="load">重试</button>
          </div>

          <ul v-else class="divide-y divide-slate-100">
            <li
              v-for="account in accounts"
              :key="account.username"
              class="grid grid-cols-1 md:grid-cols-[minmax(0,1fr)_auto] gap-x-6 gap-y-3 px-5 sm:px-6 py-4"
            >
              <div class="flex items-center gap-3 min-w-0">
                <span
                  class="w-9 h-9 rounded-full bg-brand-soft text-brand text-sm font-semibold flex items-center justify-center shrink-0"
                  aria-hidden="true"
                >{{ account.username.charAt(0).toUpperCase() }}</span>
                <div class="min-w-0">
                  <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
                    <span class="text-sm font-medium text-slate-900 break-all">{{ account.username }}</span>
                    <span v-if="account.username === user" class="chip bg-brand-soft text-brand">当前账号</span>
                  </div>
                  <p class="mt-0.5 text-xs text-slate-500">创建于 {{ formatTime(account.createdAt) }}</p>
                </div>
              </div>

              <div class="flex flex-wrap items-center gap-2 md:justify-end">
                <button type="button" class="btn btn-secondary" @click="openReset(account)">重置密码</button>
                <button
                  type="button"
                  class="btn btn-ghost-danger"
                  :disabled="accounts.length <= 1"
                  :title="accounts.length <= 1 ? '至少要保留一个账号：都删掉的话，控制台就不需要登录了' : undefined"
                  @click="deleting = account"
                >删除</button>
              </div>
            </li>
          </ul>
        </div>
        <p v-if="!loading && !loadError && accounts.length <= 1" class="mt-2 text-xs leading-5 text-slate-500">
          至少要保留一个账号：都删掉的话，控制台就不需要登录了。再添加一个之后才能删这一个。
        </p>
      </section>

      <!-- 改自己的密码 -->
      <section aria-labelledby="password-title">
        <h2 id="password-title" class="text-lg font-semibold tracking-tight text-slate-900">修改密码</h2>
        <p class="mt-1 text-[13px] leading-6 text-slate-500 max-w-[46em]">
          改的是当前账号的密码。改完立即生效：在别处用这个账号登录的会话会失效，当前这个不用重新登录。
        </p>
        <form
          class="panel mt-4 max-w-[680px] p-6 sm:p-8 space-y-4"
          novalidate
          @submit.prevent="submitChange"
          @input="changeError = ''"
        >
          <div>
            <label for="current-password" class="field-label">现在的密码</label>
            <input
              id="current-password"
              v-model="own.current"
              class="field"
              type="password"
              autocomplete="current-password"
            />
          </div>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-x-4 gap-y-4">
            <div>
              <label for="new-password" class="field-label">新密码</label>
              <input
                id="new-password"
                v-model="own.next"
                class="field"
                type="password"
                autocomplete="new-password"
              />
              <p class="field-hint">至少 {{ MIN_PASSWORD_LEN }} 个字符。</p>
            </div>
            <div>
              <label for="confirm-password" class="field-label">再输入一次新密码</label>
              <input
                id="confirm-password"
                v-model="own.confirm"
                class="field"
                type="password"
                autocomplete="new-password"
              />
            </div>
          </div>
          <p v-if="changeError" class="text-[13px] leading-6 text-red-700" role="alert">{{ changeError }}</p>
          <button type="submit" class="btn btn-primary" :disabled="changing">{{ changing ? '正在修改…' : '修改密码' }}</button>
        </form>
      </section>
    </template>

    <!-- 添加账号 -->
    <FormDialog
      :open="dialog === 'add'"
      title="添加账号"
      submit-text="添加"
      :busy="saving"
      :error="formError"
      @cancel="closeDialog"
      @clear="formError = ''"
      @submit="submitDialog"
    >
      <div>
        <label for="add-username" class="field-label">账号</label>
        <input
          id="add-username"
          v-model="form.username"
          class="field"
          autocomplete="off"
          autocapitalize="off"
          spellcheck="false"
        />
        <p class="field-hint">字母、数字、. _ @ -，最长 64 个字符。</p>
      </div>
      <div>
        <label for="add-password" class="field-label">密码</label>
        <input id="add-password" v-model="form.password" class="field" type="password" autocomplete="new-password" />
        <p class="field-hint">至少 {{ MIN_PASSWORD_LEN }} 个字符。告诉对方之后，请让对方登录后自己改掉。</p>
      </div>
      <div>
        <label for="add-confirm" class="field-label">再输入一次密码</label>
        <input id="add-confirm" v-model="form.confirm" class="field" type="password" autocomplete="new-password" />
      </div>
    </FormDialog>

    <!-- 重置密码 -->
    <FormDialog
      :open="dialog === 'reset'"
      :title="dialogTitle"
      submit-text="重置"
      :busy="saving"
      :error="formError"
      @cancel="closeDialog"
      @clear="formError = ''"
      @submit="submitDialog"
    >
      <p class="text-[13px] leading-6 text-slate-600">
        给它设一个新密码。重置之后，这个账号在别处已经登录的会话会立即失效。
      </p>
      <div>
        <label for="reset-password" class="field-label">新密码</label>
        <input
          id="reset-password"
          v-model="form.password"
          class="field"
          type="password"
          autocomplete="new-password"
        />
        <p class="field-hint">至少 {{ MIN_PASSWORD_LEN }} 个字符。</p>
      </div>
      <div>
        <label for="reset-confirm" class="field-label">再输入一次新密码</label>
        <input id="reset-confirm" v-model="form.confirm" class="field" type="password" autocomplete="new-password" />
      </div>
    </FormDialog>

    <ConfirmDialog :state="confirmDelete" @settle="onSettle" />
    <ToastStack :toasts="toasts" />
  </main>
</template>
