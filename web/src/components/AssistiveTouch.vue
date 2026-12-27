<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue';

const props = defineProps<{
  mobile: boolean;
  unlockEnabled: boolean;
  unlockBusy: boolean;
  keyboardOpen: boolean;
  status: string;
  audioStatus: string;
  audioLabel: string;
  audioEnabled: boolean;
  audioAvailable: boolean;
  returnLabel: string;
  fullscreenAvailable: boolean;
}>();
const emit = defineEmits<{ control: [event: { type: 'system'; action: string }]; audio: []; back: []; logout: [] }>();
const root = ref<HTMLElement>();
const trigger = ref<HTMLButtonElement>();
const open = ref(false);
const position = ref({ x: 0, y: 0 });
const size = ref({ width: 0, height: 0, left: 12, right: 12, top: 12, bottom: 12 });
const BUTTON = 48;
const GAP = 8;
let initialized = false;
let observer: ResizeObserver | undefined;
let drag: { id: number; sx: number; sy: number; x: number; y: number; moved: boolean } | undefined;
let suppressClick = false;

const actions = computed(() => [
  ...(props.unlockEnabled ? [{ n: props.unlockBusy ? '解锁中' : '解锁', v: 'unlock', icon: '🔓' }] : []),
  { n: '返回', v: 'back', icon: '‹' }, { n: '主页', v: 'home', icon: '⌂' },
  { n: '多任务', v: 'recent', icon: '▢' }, { n: '音量+', v: 'volume_up', icon: '＋' },
  { n: '音量−', v: 'volume_down', icon: '−' }, { n: '电源', v: 'power', icon: '⏻' },
  { n: '输入', v: 'keyboard', icon: '⌨' },
  ...(props.fullscreenAvailable ? [{ n: '全屏', v: 'fullscreen', icon: '⛶' }] : []),
]);

function clamp(value: number, low: number, high: number) {
  return Math.max(low, Math.min(value, Math.max(low, high)));
}
function bounds() {
  const s = size.value;
  return { minX: s.left, maxX: s.width - s.right - BUTTON,
    minY: s.top, maxY: s.height - s.bottom - BUTTON };
}
function measure() {
  if (!root.value || !props.mobile || props.keyboardOpen) return;
  const element = root.value;
  const old = size.value;
  const style = getComputedStyle(element);
  const width = element.clientWidth;
  const height = element.clientHeight;
  if (!width || !height) return;
  size.value = { width, height, left: parseFloat(style.paddingLeft) || 12,
    right: parseFloat(style.paddingRight) || 12, top: parseFloat(style.paddingTop) || 12,
    bottom: parseFloat(style.paddingBottom) || 12 };
  const b = bounds();
  const wasRight = !initialized || position.value.x + BUTTON / 2 >= old.width / 2;
  const y = initialized && old.height ? position.value.y / old.height * height : height * .72;
  position.value = { x: wasRight ? Math.max(b.minX, b.maxX) : b.minX, y: clamp(y, b.minY, b.maxY) };
  initialized = true;
}
const triggerStyle = computed(() => ({ left: `${position.value.x}px`, top: `${position.value.y}px` }));
const menuStyle = computed(() => {
  const s = size.value;
  const width = Math.max(0, Math.min(292, s.width - s.left - s.right));
  const above = Math.max(0, position.value.y - s.top - GAP);
  const below = Math.max(0, s.height - s.bottom - position.value.y - BUTTON - GAP);
  const up = above >= below;
  const left = clamp(position.value.x + BUTTON / 2 - width / 2, s.left, s.width - s.right - width);
  return { left: `${left}px`, width: `${width}px`, maxHeight: `${up ? above : below}px`,
    ...(up ? { bottom: `${s.height - position.value.y + GAP}px` }
      : { top: `${position.value.y + BUTTON + GAP}px` }) };
});

function closeMenu() { open.value = false; }
function action(name: string) {
  if (name !== 'unlock') closeMenu();
  emit('control', { type: 'system', action: name });
}
function down(e: PointerEvent) {
  if (!e.isPrimary || e.button !== 0) return;
  suppressClick = false;
  trigger.value?.setPointerCapture(e.pointerId);
  drag = { id: e.pointerId, sx: e.clientX, sy: e.clientY, ...position.value, moved: false };
}
function move(e: PointerEvent) {
  if (!drag || drag.id !== e.pointerId) return;
  const dx = e.clientX - drag.sx, dy = e.clientY - drag.sy;
  if (Math.hypot(dx, dy) > 5) drag.moved = true;
  if (!drag.moved) return;
  closeMenu();
  const b = bounds();
  position.value = { x: clamp(drag.x + dx, b.minX, b.maxX), y: clamp(drag.y + dy, b.minY, b.maxY) };
}
function finish(e: PointerEvent, cancelled = false) {
  if (!drag || drag.id !== e.pointerId) return;
  suppressClick = cancelled || drag.moved;
  if (drag.moved) {
    const b = bounds();
    position.value.x = position.value.x + BUTTON / 2 < size.value.width / 2
      ? b.minX : Math.max(b.minX, b.maxX);
  }
  drag = undefined;
}
function toggle() {
  if (suppressClick) { suppressClick = false; return; }
  open.value = !open.value;
}
watch(() => [props.mobile, props.keyboardOpen], () => {
  closeMenu();
  if (props.mobile && !props.keyboardOpen) requestAnimationFrame(measure);
});
onMounted(() => {
  if (root.value) { observer = new ResizeObserver(measure); observer.observe(root.value); }
  measure();
});
onBeforeUnmount(() => observer?.disconnect());
</script>

<template>
  <aside ref="root" class="remote-controls" :class="{ 'controls-hidden': mobile && keyboardOpen }"
    aria-label="设备控制" @keydown.esc="closeMenu">
    <div class="desktop-controls">
      <button v-for="a in actions" :key="a.v" class="control-button" type="button" :title="a.n" :disabled="a.v === 'unlock' && unlockBusy" @click="action(a.v)">
        <span class="control-icon" aria-hidden="true">{{ a.icon }}</span><span>{{ a.n }}</span>
      </button>
    </div>
    <template v-if="mobile && !keyboardOpen">
      <div v-if="open" class="mobile-menu-backdrop" aria-hidden="true" @click="closeMenu" />
      <button ref="trigger" type="button" class="assistive-trigger" :class="{ 'menu-open': open }"
        :style="triggerStyle" :aria-expanded="open" aria-label="设备控制菜单"
        @pointerdown="down" @pointermove="move" @pointerup="finish($event)" @pointercancel="finish($event, true)"
        @click="toggle"><span class="assistive-dot" /></button>
      <section v-if="open" class="mobile-control-menu" :style="menuStyle" aria-label="设备操作">
        <div class="mobile-status" role="status">{{ status }}<span v-if="audioStatus">{{ audioStatus }}</span></div>
        <div class="mobile-action-grid">
          <button v-for="a in actions" :key="a.v" type="button" :disabled="a.v === 'unlock' && unlockBusy" @click="action(a.v)">
            <span aria-hidden="true">{{ a.icon }}</span>{{ a.n }}
          </button>
          <button type="button" class="audio-trigger" :aria-pressed="audioEnabled" :disabled="!audioAvailable"
            @click="emit('audio')">{{ audioLabel }}</button>
        </div>
        <div class="mobile-page-actions">
          <button type="button" @click="closeMenu(); emit('back')">{{ returnLabel }}</button>
          <button type="button" @click="closeMenu(); emit('logout')">退出登录</button>
        </div>
      </section>
    </template>
  </aside>
</template>
