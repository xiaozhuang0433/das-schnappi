<script setup lang="ts">
import { onMounted, onUnmounted, reactive } from 'vue';
import HomeMascotEye from '@/components/mascots/HomeMascotEye.vue';
import { useBlink } from '@/composables/useBlink';

// 四位几何角色，配色、比例固定，通过 cqw 随容器等比缩放（设计说明见下方样式）。
// 鼠标位置 x 为 NaN 表示不跟随（尚未移动或鼠标已离开页面）。
const reduceMotion = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
const gaze = reactive({ x: Number.NaN, y: Number.NaN });
const purpleBlink = useBlink();
const blackBlink = useBlink();

function onMove(e: MouseEvent) {
  gaze.x = e.clientX;
  gaze.y = e.clientY;
}

function onLeave() {
  gaze.x = Number.NaN;
  gaze.y = Number.NaN;
}

onMounted(() => {
  if (reduceMotion) return;
  window.addEventListener('mousemove', onMove);
  document.documentElement.addEventListener('mouseleave', onLeave);
});

onUnmounted(() => {
  if (reduceMotion) return;
  window.removeEventListener('mousemove', onMove);
  document.documentElement.removeEventListener('mouseleave', onLeave);
});
</script>

<template>
  <div class="mascot-stage" aria-hidden="true">
    <div class="mascot-grid"></div>
    <div class="mascot-glow mascot-glow-a"></div>
    <div class="mascot-glow mascot-glow-b"></div>
    <div class="mascots">
      <div class="mascot mascot-purple">
        <div class="eyes">
          <HomeMascotEye :w="18" :p="7" sclera :blinking="purpleBlink" :gaze-x="gaze.x" :gaze-y="gaze.y" :reduce-motion="reduceMotion" />
          <HomeMascotEye :w="18" :p="7" sclera :blinking="purpleBlink" :gaze-x="gaze.x" :gaze-y="gaze.y" :reduce-motion="reduceMotion" />
        </div>
      </div>
      <div class="mascot mascot-black">
        <div class="eyes">
          <HomeMascotEye :w="16" :p="6" sclera :blinking="blackBlink" :gaze-x="gaze.x" :gaze-y="gaze.y" :reduce-motion="reduceMotion" />
          <HomeMascotEye :w="16" :p="6" sclera :blinking="blackBlink" :gaze-x="gaze.x" :gaze-y="gaze.y" :reduce-motion="reduceMotion" />
        </div>
      </div>
      <div class="mascot mascot-orange">
        <div class="eyes">
          <HomeMascotEye :w="12" :p="12" :gaze-x="gaze.x" :gaze-y="gaze.y" :reduce-motion="reduceMotion" />
          <HomeMascotEye :w="12" :p="12" :gaze-x="gaze.x" :gaze-y="gaze.y" :reduce-motion="reduceMotion" />
        </div>
      </div>
      <div class="mascot mascot-yellow">
        <div class="eyes">
          <HomeMascotEye :w="12" :p="12" :gaze-x="gaze.x" :gaze-y="gaze.y" :reduce-motion="reduceMotion" />
          <HomeMascotEye :w="12" :p="12" :gaze-x="gaze.x" :gaze-y="gaze.y" :reduce-motion="reduceMotion" />
        </div>
        <div class="mascot-mouth"></div>
      </div>
    </div>
  </div>
</template>

<style scoped>
/* 欢迎区的几何角色：按 550×400 设计稿写成「设计像素」，--u 把 1 设计像素换算成场景宽度的 1/550。
   底色比登录页深一两档，在浅灰页面上紫色角色不会与底色糊在一起。 */
.mascot-stage {
  position: relative;
  overflow: hidden;
  border-radius: 18px;
  width: 100%;
  aspect-ratio: 550 / 360;
  background: linear-gradient(135deg, #4C1D95, #5B21B6 55%, #6D28D9);
}
.mascot-grid {
  position: absolute;
  inset: 0;
  background-image:
    linear-gradient(to right, rgba(255, 255, 255, 0.06) 1px, transparent 1px),
    linear-gradient(to bottom, rgba(255, 255, 255, 0.06) 1px, transparent 1px);
  background-size: 22px 22px;
}
.mascot-glow {
  position: absolute;
  aspect-ratio: 1;
  border-radius: 9999px;
  filter: blur(44px);
  background: rgba(255, 255, 255, 0.1);
}
.mascot-glow-a {
  width: 52%;
  right: 6%;
  top: -16%;
}
.mascot-glow-b {
  width: 80%;
  left: -16%;
  bottom: -40%;
  background: rgba(255, 255, 255, 0.06);
}
.mascots {
  --u: 0.18182cqw;
  container-type: inline-size;
  position: absolute;
  left: 50%;
  bottom: 0;
  width: min(84%, 400px);
  aspect-ratio: 550 / 400;
  transform: translateX(-50%);
}
.mascot {
  position: absolute;
  bottom: 0;
}
.mascot .eyes {
  position: absolute;
  display: flex;
}
.mascot-purple {
  left: calc(var(--u) * 70);
  width: calc(var(--u) * 180);
  height: calc(var(--u) * 400);
  border-radius: calc(var(--u) * 10) calc(var(--u) * 10) 0 0;
  background: #6C3FF5;
  z-index: 1;
}
.mascot-purple .eyes {
  left: 25%;
  top: 10%;
  gap: 17.8%;
}
.mascot-black {
  left: calc(var(--u) * 240);
  width: calc(var(--u) * 120);
  height: calc(var(--u) * 310);
  border-radius: calc(var(--u) * 8) calc(var(--u) * 8) 0 0;
  background: #2D2D2D;
  z-index: 2;
}
.mascot-black .eyes {
  left: 21.7%;
  top: 10.3%;
  gap: 20%;
}
.mascot-orange {
  left: 0;
  width: calc(var(--u) * 240);
  height: calc(var(--u) * 200);
  border-radius: 50% 50% 0 0 / 60% 60% 0 0;
  background: #FF9B6B;
  z-index: 3;
}
.mascot-orange .eyes {
  left: 34.2%;
  top: 45%;
  gap: 13.3%;
}
.mascot-yellow {
  left: calc(var(--u) * 310);
  width: calc(var(--u) * 140);
  height: calc(var(--u) * 230);
  border-radius: 50% 50% 0 0 / 30.4% 30.4% 0 0;
  background: #E8D754;
  z-index: 4;
}
.mascot-yellow .eyes {
  left: 37.1%;
  top: 17.4%;
  gap: 17.1%;
}
.mascot-mouth {
  position: absolute;
  left: 28.6%;
  top: 38.3%;
  width: 57.1%;
  height: calc(var(--u) * 4);
  border-radius: 9999px;
  background: #2D2D2D;
}
@supports not (width: 1cqw) {
  .mascots {
    display: none;
  }
}
</style>
