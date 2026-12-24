<script setup lang="ts">
import { computed, ref } from 'vue';

const props = defineProps<{
  w: number;
  p: number;
  sclera?: boolean;
  blinking?: boolean;
  gazeX: number;
  gazeY: number;
  reduceMotion: boolean;
}>();

const eyeRef = ref<HTMLElement | null>(null);
const designPx = (n: number) => `calc(var(--u) * ${n})`;

const offset = computed(() => {
  const el = eyeRef.value;
  if (!el || props.reduceMotion || !Number.isFinite(props.gazeX)) {
    return { x: 0, y: 0 };
  }
  const r = el.getBoundingClientRect();
  const dx = props.gazeX - (r.left + r.width / 2);
  const dy = props.gazeY - (r.top + r.height / 2);
  const limit = r.width * (props.sclera ? 0.28 : 0.4);
  const d = Math.min(Math.hypot(dx, dy), limit);
  const a = Math.atan2(dy, dx);
  return { x: Math.cos(a) * d, y: Math.sin(a) * d };
});
</script>

<template>
  <div
    ref="eyeRef"
    class="eye"
    :class="{ 'eye-ball': sclera }"
    :style="{ width: designPx(w), height: blinking ? designPx(2) : designPx(w) }"
  >
    <div
      v-if="!blinking"
      class="pupil"
      :style="{
        width: designPx(p),
        height: designPx(p),
        transform: `translate(${offset.x}px, ${offset.y}px)`,
      }"
    ></div>
  </div>
</template>

<style scoped>
.eye {
  display: flex;
  align-items: center;
  justify-content: center;
  border-radius: 9999px;
  overflow: hidden;
  transition: height 0.1s ease-out;
}
.eye-ball {
  background: #fff;
}
.pupil {
  border-radius: 9999px;
  background: #2D2D2D;
  transition: transform 0.1s ease-out;
}
</style>
