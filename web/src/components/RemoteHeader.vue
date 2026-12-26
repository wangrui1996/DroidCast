<script setup lang="ts">
defineProps<{
  status: string;
  audioStatus: string;
  audioLabel: string;
  audioEnabled: boolean;
  audioAvailable: boolean;
  returnLabel: string;
}>();
const emit = defineEmits<{ audio: []; back: []; logout: [] }>();
</script>

<template>
  <header class="remote-header">
    <div class="remote-brand">
      <strong>DroidCast</strong>
      <span class="connection-state" :title="status">{{ status }}</span>
      <span v-if="audioStatus" role="status" class="audio-state" :title="audioStatus">{{ audioStatus }}</span>
    </div>
    <div class="remote-actions">
      <button type="button" class="audio-trigger" :aria-pressed="audioEnabled" :disabled="!audioAvailable"
        @click="emit('audio')">{{ audioLabel }}</button>
      <button type="button" @click="emit('back')">{{ returnLabel }}</button>
      <button type="button" @click="emit('logout')">退出</button>
    </div>
  </header>
</template>
