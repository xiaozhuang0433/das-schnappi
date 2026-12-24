<script setup lang="ts">
import { useRoute } from 'vue-router';

// 标题与说明来自路由的 meta，由 router/index.ts 按 TOP_NAV 生成
const route = useRoute();
</script>

<template>
  <main class="flex-1 w-full max-w-6xl mx-auto px-4 sm:px-6 pt-6 sm:pt-10 pb-12">
    <div class="panel max-w-2xl mx-auto p-8 sm:p-10 text-center">
      <h1 class="text-xl font-semibold tracking-tight text-slate-900">{{ route.meta.title }}</h1>
      <p class="mt-3 text-[14px] leading-7 text-slate-600">{{ route.meta.description }}</p>
      <p class="mt-6 inline-flex items-center gap-1.5 text-xs font-medium text-amber-700">
        <span class="w-2 h-2 rounded-full bg-amber-500" aria-hidden="true"></span>
        尚未实现
      </p>
    </div>
  </main>
</template>
