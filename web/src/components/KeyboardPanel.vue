<script setup lang="ts">
import { ref, watch } from 'vue';

const props = defineProps<{ visible: boolean }>();
const emit = defineEmits<{ send: [text: string]; close: [] }>();
const panel = ref<HTMLFormElement>();
const input = ref<HTMLInputElement>();
const text = ref('');
const composing = ref(false);

function focus() {
  // The panel stays mounted. Reveal it immediately so mobile browsers can
  // focus the input inside the original user gesture (no timer or await).
  if (panel.value) panel.value.hidden = false;
  input.value?.focus({ preventScroll: true });
}

function close() {
  input.value?.blur();
  composing.value = false;
  emit('close');
}

function submit() {
  if (!text.value || composing.value) return;
  emit('send', text.value);
  text.value = '';
  close();
}

function keydown(event: KeyboardEvent) {
  if (event.isComposing || composing.value || event.keyCode === 229) return;
  if (event.key === 'Enter') {
    event.preventDefault();
    submit();
  } else if (event.key === 'Escape') {
    event.preventDefault();
    close();
  }
}

watch(() => props.visible, visible => {
  if (!visible) {
    composing.value = false;
    input.value?.blur();
  }
});

defineExpose({ focus });
</script>

<template>
  <form ref="panel" class="keyboard-panel" :hidden="!visible" aria-label="Android 文字输入"
    @submit.prevent="submit">
    <input ref="input" v-model="text" type="text" inputmode="text" enterkeyhint="send"
      autocomplete="off" placeholder="输入要发送的文字" aria-label="输入要发送的文字"
      @compositionstart="composing = true" @compositionend="composing = false"
      @keydown="keydown" />
    <button class="keyboard-send" type="submit" :disabled="!text || composing">发送</button>
    <button type="button" aria-label="关闭文字输入" @click="close">关闭</button>
  </form>
</template>
