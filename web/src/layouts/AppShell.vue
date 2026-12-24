<script setup lang="ts">
import { computed } from 'vue';
import { RouterView, useRoute } from 'vue-router';
import AppHeader from '@/components/AppHeader.vue';

const route = useRoute();

const activeNav = computed(() => String(route.meta.nav || ''));
</script>

<template>
  <div class="min-h-screen flex flex-col">
    <AppHeader :active="activeNav" />

    <RouterView />
  </div>
</template>
