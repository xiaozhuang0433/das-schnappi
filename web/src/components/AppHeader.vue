<script setup lang="ts">
import { RouterLink } from 'vue-router';
import AppIcon from '@/components/AppIcon.vue';
import { TOP_NAV } from '@/utils/nav';

// active 是当前页对应的菜单项（路由的 meta.nav），顶栏据此高亮
defineProps<{
  active: string;
}>();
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

      <!-- 右侧：留给状态展示（由页面通过插槽放入） -->
      <div class="flex items-center gap-2.5 shrink-0">
        <slot name="status"></slot>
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
