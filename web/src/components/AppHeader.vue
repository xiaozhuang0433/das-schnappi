<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue';
import { RouterLink, useRouter } from 'vue-router';
import AppIcon from '@/components/AppIcon.vue';
import { useSession } from '@/composables/useSession';
import { TOP_NAV } from '@/utils/nav';

// active 是当前页对应的菜单项（路由的 meta.nav），顶栏据此高亮
defineProps<{
  active: string;
}>();

const router = useRouter();
// user 有值才显示右上角的账号菜单（没有启用登录时它一直是 null）
const { user, logout } = useSession();

// ---------- 右上角的账号菜单 ----------
const menuOpen = ref(false);
const loggingOut = ref(false);
const userMenuRef = ref<HTMLElement | null>(null);
const avatarChar = computed(() => user.value?.[0]?.toUpperCase() || '');

function onDocClick(e: MouseEvent) {
  // 点到菜单外面就收起
  if (menuOpen.value && userMenuRef.value && !userMenuRef.value.contains(e.target as Node)) {
    menuOpen.value = false;
  }
}

function onKeyDown(e: KeyboardEvent) {
  if (e.key === 'Escape') menuOpen.value = false;
}

onMounted(() => {
  document.addEventListener('click', onDocClick);
  document.addEventListener('keydown', onKeyDown);
});

onUnmounted(() => {
  document.removeEventListener('click', onDocClick);
  document.removeEventListener('keydown', onKeyDown);
});

async function doLogout(): Promise<void> {
  if (loggingOut.value) return;
  loggingOut.value = true;
  menuOpen.value = false;
  await logout();
  await router.replace('/login');
  loggingOut.value = false;
}
</script>

<!-- 浮层（弹窗、提示）不要放进 <header> 里面：顶栏带背景模糊（backdrop-filter），fixed 定位的子元素会被它框住 -->
<template>
  <header class="sticky top-0 z-30 bg-white/95 backdrop-blur-sm border-b border-slate-200/80">
    <div class="h-14 px-4 sm:px-6 flex items-center justify-between gap-3">
      <!-- 左侧：品牌 + 控制台菜单（≥ md 与品牌同一行；更窄时菜单挪到下面一行，见底部） -->
      <div class="flex items-center min-w-0 h-full">
        <RouterLink to="/" class="flex items-center gap-2.5 shrink-0 group" aria-label="das-schnappi 概览">
          <span class="w-7 h-7 rounded-lg bg-brand flex items-center justify-center text-white group-hover:bg-brand-hover transition-colors">
            <AppIcon name="brand" />
          </span>
          <span class="text-[15px] font-semibold tracking-tight text-slate-900">das-schnappi</span>
        </RouterLink>

        <span class="hidden md:block h-4 w-px bg-slate-200 mx-4 shrink-0" aria-hidden="true"></span>

        <nav aria-label="控制台菜单" class="hidden md:flex items-center gap-1 h-full">
          <RouterLink
            v-for="item in TOP_NAV"
            :key="item.key"
            :to="item.to"
            :aria-current="active === item.key ? 'page' : undefined"
            :title="item.pending ? `${item.label}（尚未实现）` : undefined"
            class="relative h-full px-3 flex items-center gap-1.5 text-[13.5px] whitespace-nowrap transition-colors"
            :class="active === item.key ? 'text-brand font-medium' : 'text-slate-600 hover:text-slate-900'"
          >
            <AppIcon :name="item.icon" />
            <span>{{ item.label }}</span>
            <!-- 还没有实现的模块：菜单项旁标一个小圆点 -->
            <span v-if="item.pending" class="w-1.5 h-1.5 rounded-full bg-amber-400" aria-hidden="true"></span>
            <span v-if="active === item.key" class="absolute bottom-0 left-2.5 right-2.5 h-[2px] bg-brand rounded-t-full" aria-hidden="true"></span>
          </RouterLink>
        </nav>
      </div>

      <!-- 右侧：状态展示的插槽 + 当前登录的账号 -->
      <div class="flex items-center gap-2.5 shrink-0">
        <slot name="status"></slot>

        <div v-if="user" ref="userMenuRef" class="relative">
          <button
            type="button"
            :aria-expanded="menuOpen"
            aria-haspopup="menu"
            class="flex items-center gap-2 pl-1.5 pr-2.5 py-1 rounded-full border border-slate-200/80 bg-white hover:bg-slate-50 hover:border-slate-300 transition-colors"
            @click="menuOpen = !menuOpen"
          >
            <span class="w-6 h-6 rounded-full bg-brand-soft text-brand text-xs font-semibold flex items-center justify-center" aria-hidden="true">{{ avatarChar }}</span>
            <span class="text-[13px] font-medium text-slate-700 max-w-[120px] truncate">{{ user }}</span>
            <svg class="w-3.5 h-3.5 text-slate-400 transition-transform duration-150" :class="menuOpen ? 'rotate-180' : ''" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <path d="m6 9 6 6 6-6" />
            </svg>
          </button>

          <div
            v-show="menuOpen"
            role="menu"
            aria-label="账号菜单"
            class="absolute right-0 mt-2 w-52 rounded-xl bg-white border border-slate-200/90 shadow-lg shadow-slate-900/5 py-1.5 z-40"
          >
            <!-- 密码在配置文件里改，所以这里只有退出 -->
            <button
              type="button"
              role="menuitem"
              :disabled="loggingOut"
              class="w-full flex items-center gap-2 px-3.5 py-2 text-[13px] text-red-600 hover:bg-red-50 transition-colors text-left disabled:opacity-50"
              @click="doLogout"
            >
              <svg class="w-4 h-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4" />
                <polyline points="16 17 21 12 16 7" />
                <line x1="21" y1="12" x2="9" y2="12" />
              </svg>
              <span>{{ loggingOut ? '正在退出…' : '退出登录' }}</span>
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- 窄屏菜单条：< md 时菜单独占一行，一行放不下就换行，不裁切、不横向滚动 -->
    <nav aria-label="控制台菜单（移动端）" class="md:hidden flex flex-wrap items-center gap-x-1 min-h-10 px-3 border-t border-slate-100">
      <RouterLink
        v-for="item in TOP_NAV"
        :key="item.key"
        :to="item.to"
        :aria-current="active === item.key ? 'page' : undefined"
        :title="item.pending ? `${item.label}（尚未实现）` : undefined"
        class="relative h-10 px-2 flex items-center gap-1.5 text-[13px] whitespace-nowrap transition-colors"
        :class="active === item.key ? 'text-brand font-medium' : 'text-slate-600'"
      >
        <AppIcon :name="item.icon" />
        <span>{{ item.label }}</span>
        <span v-if="item.pending" class="w-1.5 h-1.5 rounded-full bg-amber-400" aria-hidden="true"></span>
        <span v-if="active === item.key" class="absolute bottom-0 left-2 right-2 h-[2px] bg-brand rounded-t-full" aria-hidden="true"></span>
      </RouterLink>
    </nav>
  </header>
</template>
