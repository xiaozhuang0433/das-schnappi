<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import AppIcon from '@/components/AppIcon.vue';
import { login, useSession } from '@/composables/useSession';

const route = useRoute();
const router = useRouter();
const { user, loginEnabled, ensureSession } = useSession();

const username = ref('');
const password = ref('');
const error = ref('');
const loading = ref(false);
const usernameInput = ref<HTMLInputElement | null>(null);

// 登录后跳转的地址（?next=）。只接受本站相对路径，防跳转钓鱼
const nextUrl = computed(() => {
  const raw = typeof route.query.next === 'string' ? route.query.next : '/';
  return raw.startsWith('/') && !raw.startsWith('//') ? raw : '/';
});

onMounted(async () => {
  // 直接打开这个页面时还不知道服务端的登录态，先问一次
  if (loginEnabled.value === null) await ensureSession();
  // 已经登录的人（或者刚从别的页面过来、本地还记着登录态的人）直接送回原来的页面
  if (user.value) {
    void router.replace(nextUrl.value);
    return;
  }
  // 网关里一个账号都没有：登录是关着的，没有账号可登录。先去创建第一个账号
  if (loginEnabled.value === false) {
    void router.replace('/accounts');
    return;
  }
  usernameInput.value?.focus();
});

async function submit(): Promise<void> {
  if (loading.value) return;
  error.value = '';
  loading.value = true;
  try {
    await login(username.value.trim(), password.value);
    await router.replace(nextUrl.value);
  } catch (err) {
    // 服务端给的说明已经写明原因（账号或密码错误、尝试次数过多等），原样显示
    error.value = err instanceof Error && err.message ? err.message : '登录失败，请稍后再试';
  } finally {
    loading.value = false;
  }
}
</script>

<template>
  <main class="min-h-screen flex flex-col items-center justify-center px-4 py-12">
    <div class="w-full max-w-[380px]">
      <div class="flex items-center justify-center gap-2.5 mb-8">
        <span class="w-8 h-8 rounded-lg bg-brand flex items-center justify-center text-white">
          <AppIcon name="brand" size-class="w-[18px] h-[18px]" />
        </span>
        <span class="text-lg font-semibold tracking-tight text-slate-900">das-schnappi</span>
      </div>

      <form class="panel p-6 sm:p-8" novalidate @submit.prevent="submit">
        <h1 class="text-lg font-semibold tracking-tight text-slate-900">登录控制台</h1>
        <p class="mt-1.5 text-[13px] leading-6 text-slate-500">用控制台的登录账号登录。忘了密码，请让另一个账号在「登录账号」页里重置。</p>

        <div class="mt-6 space-y-4">
          <div>
            <label for="username" class="field-label">账号</label>
            <input
              id="username"
              ref="usernameInput"
              v-model="username"
              class="field"
              autocomplete="username"
              autocapitalize="off"
              spellcheck="false"
              required
            />
          </div>
          <div>
            <label for="password" class="field-label">密码</label>
            <input
              id="password"
              v-model="password"
              class="field"
              type="password"
              autocomplete="current-password"
              required
            />
          </div>
        </div>

        <p v-if="error" class="mt-4 text-[13px] leading-6 text-red-700" role="alert">{{ error }}</p>

        <button type="submit" class="btn btn-primary w-full h-10 text-sm mt-6" :disabled="loading">
          {{ loading ? '登录中…' : '登录' }}
        </button>
      </form>
    </div>
  </main>
</template>
