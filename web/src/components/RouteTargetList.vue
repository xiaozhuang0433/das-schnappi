<script setup lang="ts">
import type { RouteTarget } from '@/types/route';
import type { Upstream } from '@/types/upstream';
import { formatShare } from '@/utils/format';
import { upstreamName } from '@/utils/upstream';

defineProps<{
  /** 路由名。目标没写上游模型名时，按它去要这个模型 */
  name: string;
  targets: RouteTarget[];
  /** 全部上游，用来把标识换成显示名称 */
  upstreams: Upstream[];
}>();
</script>

<template>
  <ul class="space-y-2.5">
    <li
      v-for="(target, i) in targets"
      :key="i"
      class="grid grid-cols-1 sm:grid-cols-[8.5rem_minmax(0,1fr)] gap-x-5 gap-y-0.5"
    >
      <!-- 分到的请求：有权重的目标画一条按比例长短的横条；备用的不参与分配，只标出来 -->
      <div class="flex min-w-0 items-center gap-2.5">
        <template v-if="target.share > 0">
          <div class="h-1.5 flex-1 overflow-hidden rounded-full bg-slate-100" aria-hidden="true">
            <div class="h-full rounded-full bg-brand" :style="{ width: `${target.share * 100}%` }"></div>
          </div>
          <span class="w-9 shrink-0 text-right text-xs tabular-nums text-slate-600">{{ formatShare(target.share) }}</span>
        </template>
        <span v-else class="chip bg-amber-50 text-amber-800 ring-1 ring-inset ring-amber-200">备用</span>
      </div>
      <!-- 标签和取值写成一行：模板里元素之间换了行的话，空白会被去掉，「上游」和它的名字就粘在一起了 -->
      <div class="min-w-0 text-[13px] leading-6 text-slate-700"><span class="text-slate-500">上游</span> <span class="break-all font-medium text-slate-900">{{ upstreamName(upstreams, target.upstream) }}</span> <span class="mx-1.5 text-slate-300" aria-hidden="true">·</span> <span class="text-slate-500">模型</span> <code class="break-all font-mono text-slate-900">{{ target.model || name }}</code> <span v-if="!target.model" class="text-xs text-slate-400">（和路由名相同）</span></div>
    </li>
  </ul>
</template>
