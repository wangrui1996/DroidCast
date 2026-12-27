<script setup lang="ts">
import { ref, onMounted, onBeforeUnmount } from 'vue';
const emit = defineEmits<{ submit: [pin: string]; cancel: [] }>();
const digits = ref('');
const keys = ['1','2','3','4','5','6','7','8','9','删除','0','确认'];
function press(key: string) {
  if (key === '删除') digits.value = digits.value.slice(0,-1);
  else if (key === '确认') {
    if (digits.value.length >= 4) { emit('submit', digits.value); digits.value = ''; }
  } else if (digits.value.length < 16) digits.value += key;
}
function onKey(e: KeyboardEvent) {
  if (e.altKey || e.ctrlKey || e.metaKey || e.isComposing) return;
  if (!/^(?:[0-9]|Backspace|Enter|Escape)$/.test(e.key)) return;
  e.preventDefault();
  e.stopImmediatePropagation();
  if (e.repeat) return;
  if (e.key === 'Escape') emit('cancel');
  else press(e.key === 'Enter' ? '确认' : e.key === 'Backspace' ? '删除' : e.key);
}
function erase() { digits.value = ''; }
onMounted(() => {
  window.addEventListener('keydown', onKey, true);
  window.addEventListener('blur', erase);
});
onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKey, true);
  window.removeEventListener('blur', erase);
  erase();
});
</script>
<template>
  <div class="dots" :aria-label="'已输入 ' + digits.length + ' 位'">{{ '●'.repeat(digits.length) || '请输入 4–16 位数字' }}</div>
  <div class="pad">
    <button v-for="key in keys" :key="key" type="button" :disabled="key === '确认' && digits.length < 4"
      @click="press(key)">{{ key }}</button>
  </div>
</template>
<style scoped>
.dots { font-size: 14px; letter-spacing: 2px; margin: 14px 0; overflow-wrap:anywhere; }
.pad { display:grid; grid-template-columns: repeat(3,1fr); gap:8px; }
.pad button { color:white; border:1px solid #ffffff12; background:#29374b; border-radius:12px; min-height:45px; font-size:18px; touch-action:manipulation; cursor:pointer; }
.pad button:last-child {background:#245fd6}
.pad button:disabled {opacity:.42}
.pad button:active {background:#456389}
</style>
