<script setup lang="ts">
import { RouterLink } from 'vue-router';
</script>

<template>
  <main class="flex-1 flex items-center justify-center px-4 py-16">
    <div class="panel max-w-md w-full p-8 text-center">
      <p class="text-xs font-mono text-slate-400">404</p>
      <h1 class="mt-1 text-lg font-semibold text-slate-900">找不到这个页面</h1>
      <p class="mt-2 text-[13px] text-slate-500">地址可能有误，或者这个功能还没有做。</p>
      <div class="mt-6 flex items-center justify-center gap-2">
        <RouterLink to="/" class="btn btn-primary">回概览</RouterLink>
      </div>
    </div>
  </main>
</template>
