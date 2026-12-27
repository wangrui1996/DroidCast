<script setup lang="ts">
import PinKeyboard from './PinKeyboard.vue';
defineProps<{ title: string; detail: string; busy: boolean; keypad: boolean; canRequest: boolean; submitting: boolean }>();
defineEmits<{ request: []; hide: []; submit: [pin: string] }>();
</script>
<template>
  <section class="unlock-card" role="dialog" aria-labelledby="unlock-title" @pointerdown.stop>
    <svg viewBox="0 0 24 24" width="30" height="30" fill="none" stroke="#93c5fd" stroke-width="1.7" aria-hidden="true">
      <rect x="5" y="10" width="14" height="11" rx="3"/><path d="M8 10V7a4 4 0 0 1 8 0v3M12 14v3"/>
    </svg>
    <div aria-live="polite"><h2 id="unlock-title">{{ title }}</h2><p>{{ detail }}</p></div>
    <div v-if="busy || submitting" class="progress"></div>
    <PinKeyboard v-if="keypad" @submit="$emit('submit', $event)" @cancel="$emit('hide')" />
    <p v-else-if="!busy && !submitting" class="tip">系统可能隐藏密码界面，投屏暂时黑屏。</p>
    <button v-if="canRequest" type="button" class="primary" @click="$emit('request')">{{ busy ? '手动接管' : '手动输入 PIN' }}</button>
    <button v-if="!busy && !submitting" type="button" @click="$emit('hide')">{{ keypad ? '取消' : '暂时隐藏' }}</button>
  </section>
</template>
<style scoped>
.unlock-card { position:absolute; z-index:50; top:50%; left:50%; transform:translate(-50%,-50%); width:min(330px,90%); max-height:82%; overflow:auto; box-sizing:border-box; background:#111d30f7; color:white; padding:22px; border:1px solid #ffffff24; border-radius:20px; text-align:center; box-shadow:0 12px 48px #0007; }
h2 { font-size:19px; margin:8px 0; }
p { font-size:14px; line-height:1.6; margin:6px 0; color:#dbe7fa; }
.tip { font-size:12px; color:#a8bad2; }
.unlock-card > button { cursor:pointer; display:block; width:100%; border:0; color:#c5d9f9; background:transparent; margin-top:10px; padding:11px; font-size:14px; border-radius:10px; }
.unlock-card > .primary { background:#2563eb; color:white; }
.progress { margin:16px auto 4px; width:18px;height:18px; border:2px solid #415471; border-top-color:#a9cdff;border-radius:50%;animation:turn .9s linear infinite; }
@keyframes turn { to { transform:rotate(360deg) } }
</style>
