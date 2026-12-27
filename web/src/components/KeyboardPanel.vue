<script setup lang="ts">
import { ref, watch } from 'vue';

const props = defineProps<{ visible: boolean; sensitive: boolean; busy: boolean }>();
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
  if (!text.value || composing.value || props.busy) return;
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
    text.value = '';
    composing.value = false;
    input.value?.blur();
  }
});

// Never carry an unfinished credential into a newly unlocked app.
watch(() => props.sensitive, () => { text.value = ''; });
defineExpose({ focus });
</script>

<template>
  <form ref="panel" class="keyboard-panel" :hidden="!visible" aria-label="Android 文字输入"
    @submit.prevent="submit">
    <input ref="input" v-model="text" :type="sensitive ? 'password' : 'text'" inputmode="text" :spellcheck="!sensitive" enterkeyhint="send"
      autocomplete="off" :placeholder="sensitive ? '确认手机密码框已聚焦后输入' : '输入要发送的文字'" aria-label="发送到手机"
      @compositionstart="composing = true" @compositionend="composing = false"
      @keydown="keydown" />
    <button class="keyboard-send" type="submit" :disabled="!text || composing || busy">发送</button>
    <button type="button" aria-label="关闭文字输入" @click="close">关闭</button>
  </form>
</template>
