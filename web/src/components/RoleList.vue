<script setup lang="ts">
import { computed } from 'vue';

// 把一条角色序列（如 "system, user"）显示成一排标签，转换规则的页面上用来对照转换前后
const props = defineProps<{
  roles: string;
}>();

// 各角色的配色；角色是中间格式里的那几种（见 types/rules.ts 的 TransformPreview）
const TONES: Record<string, string> = {
  system: 'bg-violet-50 text-violet-700 border-violet-200/80',
  user: 'bg-sky-50 text-sky-700 border-sky-200/80',
  assistant: 'bg-emerald-50 text-emerald-700 border-emerald-200/80',
  developer: 'bg-amber-50 text-amber-700 border-amber-200/80',
  tool: 'bg-orange-50 text-orange-700 border-orange-200/80',
};
const FALLBACK = 'bg-slate-100 text-slate-600 border-slate-200/80';

const list = computed(() => (props.roles ? props.roles.split(', ') : []));
</script>

<template>
  <span v-if="!list.length" class="text-xs text-slate-400">（没有消息）</span>
  <span v-else class="inline-flex flex-wrap items-center gap-1" :aria-label="`角色顺序：${roles}`">
    <span v-for="(role, i) in list" :key="i" class="chip border px-2 py-0 font-mono" :class="TONES[role] ?? FALLBACK">{{ role }}</span>
  </span>
</template>
