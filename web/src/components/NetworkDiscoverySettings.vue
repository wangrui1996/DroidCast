<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { loadSystemSettings, saveNetworkDiscoverySettings, type SystemSettings } from '../api/settings';

const emit = defineEmits<{ close: []; saved: [value: SystemSettings] }>();
const cidr = ref('');
const port = ref('5555');
const loading = ref(false);
const ready = ref(false);
const error = ref('');
const initial = ref('');
const snapshot = computed(() => JSON.stringify([cidr.value.trim(), port.value]));
const dirty = computed(() => ready.value && snapshot.value !== initial.value);
const validPort = computed(() => /^\d+$/.test(port.value) && Number(port.value) >= 1 && Number(port.value) <= 65535);

async function load(): Promise<void> {
  loading.value = true;
  error.value = '';
  try {
    const value = await loadSystemSettings();
    cidr.value = value.networkScanCIDR;
    port.value = String(value.networkScanPort);
    initial.value = snapshot.value;
    ready.value = true;
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '读取扫描配置失败';
  } finally { loading.value = false; }
}
function close(): void {
  if (loading.value) return;
  if (dirty.value && !window.confirm('存在未保存修改，确定放弃吗？')) return;
  emit('close');
}
async function save(): Promise<void> {
  if (loading.value || !dirty.value || !validPort.value) return;
  loading.value = true;
  error.value = '';
  try {
    const value = await saveNetworkDiscoverySettings({ networkScanCIDR: cidr.value.trim(), networkScanPort: Number(port.value) });
    emit('saved', value);
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '保存扫描配置失败';
  } finally { loading.value = false; }
}
onMounted(() => void load());
</script>

<template>
  <Teleport to="body">
    <div class="network-backdrop" @click.self="close" @keydown.esc="close">
      <form class="network-dialog" role="dialog" aria-modal="true" aria-labelledby="network-title" @submit.prevent="save">
        <header><h2 id="network-title">网络扫描配置</h2><button type="button" class="secondary" :disabled="loading" aria-label="关闭" @click="close">×</button></header>
        <div class="network-content">
          <label>扫描网段<input v-model.trim="cidr" :disabled="loading || !ready" placeholder="10.10.0.0/24" /></label>
          <p>私有 IPv4 CIDR，掩码 /22 至 /30，最多 1024 个地址。留空禁用自动发现。</p>
          <label>扫描端口<input v-model="port" :disabled="loading || !ready" type="text" inputmode="numeric" /></label>
          <p>默认 5555，同时用于通过 USB 启用 TCP ADB。</p>
          <p v-if="!validPort" class="error">端口必须为 1 至 65535 的整数。</p>
          <p v-if="error" class="error" role="alert">{{ error }}</p>
          <button v-if="!ready && !loading" type="button" class="secondary" @click="load">重新读取</button>
        </div>
        <footer><button type="button" class="secondary" :disabled="loading" @click="close">取消</button><button type="submit" :disabled="loading || !dirty || !validPort">{{ loading ? '处理中…' : '保存配置' }}</button></footer>
      </form>
    </div>
  </Teleport>
</template>

<style scoped>
.network-backdrop{position:fixed;inset:0;z-index:1001;display:grid;place-items:center;padding:16px;background:#000a;backdrop-filter:blur(5px)}
.network-dialog{box-sizing:border-box;width:min(100%,480px);max-height:calc(100dvh - 32px);display:grid;grid-template-rows:auto minmax(0,1fr) auto;overflow:hidden;background:#171d28;color:#f4f6fb;border:1px solid #39465a;border-radius:16px;box-shadow:0 24px 80px #0009;font:14px system-ui,sans-serif}
header,footer{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:16px 20px}header{border-bottom:1px solid #303949}h2{margin:0;font-size:18px}footer{justify-content:flex-end;border-top:1px solid #303949}
.network-content{display:grid;gap:10px;padding:20px;overflow:auto;min-height:0}label{display:grid;gap:7px}input{box-sizing:border-box;width:100%;min-width:0;padding:11px;border:1px solid #3b4658;border-radius:8px;background:#0f131b;color:#fff}p{margin:0;color:#9aa5b5;font-size:12px;line-height:1.5}.error{color:#f87171}button{padding:10px 14px;border:0;border-radius:8px;background:#2563eb;color:white;cursor:pointer;font-weight:600}.secondary{background:#303949}button:disabled{opacity:.45;cursor:not-allowed}
</style>
