<script setup lang="ts">
import type { IconName } from '@/types/icon';

withDefaults(
  defineProps<{
    name: IconName;
    sizeClass?: string;
  }>(),
  { sizeClass: 'w-4 h-4' },
);
</script>

<template>
  <svg
    :class="[sizeClass, 'shrink-0']"
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    stroke-width="1.8"
    stroke-linecap="round"
    stroke-linejoin="round"
    aria-hidden="true"
  >
    <template v-if="name === 'brand'">
      <path d="M12 3l1.5 4.5L18 9l-4.5 1.5L12 15l-1.5-4.5L6 9l4.5-1.5L12 3z" />
      <path d="M5 19l1 3 3 1-3 1-1 3-1-3-3-1 3-1 1-3z" />
      <path d="M19 11l1 2 2 1-2 1-1 2-1-2-2-1 2-1 1-2z" />
    </template>
    <template v-else-if="name === 'grid'">
      <rect x="3" y="3" width="7" height="7" rx="1.5" />
      <rect x="14" y="3" width="7" height="7" rx="1.5" />
      <rect x="14" y="14" width="7" height="7" rx="1.5" />
      <rect x="3" y="14" width="7" height="7" rx="1.5" />
    </template>
    <template v-else-if="name === 'upstream'">
      <rect x="3" y="3" width="18" height="7" rx="1.5" />
      <rect x="3" y="14" width="18" height="7" rx="1.5" />
      <path d="M7 6.5h.01" />
      <path d="M7 17.5h.01" />
    </template>
    <template v-else-if="name === 'route'">
      <path d="M3 12h5" />
      <path d="M8 12l4-5h9" />
      <path d="M8 12l4 5h9" />
    </template>
    <template v-else-if="name === 'rules'">
      <path d="M8 3 4 7l4 4" />
      <path d="M4 7h16" />
      <path d="m16 21 4-4-4-4" />
      <path d="M20 17H4" />
    </template>
    <template v-else-if="name === 'key'">
      <circle cx="7.5" cy="15.5" r="4.5" />
      <path d="m10.8 12.2 9.2-9.2" />
      <path d="m15.5 7.5 3 3" />
      <path d="m18.5 4.5 2.5 2.5" />
    </template>
    <template v-else-if="name === 'user'">
      <path d="M19 21v-2a4 4 0 0 0-4-4H9a4 4 0 0 0-4 4v2" />
      <circle cx="12" cy="7" r="4" />
    </template>
    <template v-else>
      <path d="M21 8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16Z" />
      <path d="m3.3 7 8.7 5 8.7-5" />
      <path d="M12 22V12" />
    </template>
  </svg>
</template>
