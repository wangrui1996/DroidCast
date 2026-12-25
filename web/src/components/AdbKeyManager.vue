<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { adbKeyError, applyAdbKeys, deleteAdbKey, importAdbKey, listAdbKeys, MAX_ADB_KEY_SIZE, type AdbKey, type AdbKeyState } from '../api/adbKeys';
const emit = defineEmits<{ close: []; changed: [state: AdbKeyState]; applied: [] }>();
const state = ref<AdbKeyState | null>(null);
const busy = ref(false);
const error = ref('');
const message = ref('');
const name = ref('');
const file = ref<File | null>(null);
const fileInput = ref<HTMLInputElement | null>(null);
const canImport = computed(() => !!state.value && !!name.value.trim() && !!file.value && !busy.value);
function publish(value: AdbKeyState): void { state.value = value; emit('changed', value); }
async function run(action: () => Promise<void>): Promise<void> {
  if (busy.value) return;
  busy.value = true; error.value = ''; message.value = '';
  try { await action(); } catch (cause) { error.value = adbKeyError(cause); } finally { busy.value = false; }
}
function load(): Promise<void> { return run(async () => publish(await listAdbKeys())); }
function choose(event: Event): void {
  const input = event.target as HTMLInputElement;
  const selected = input.files?.[0] ?? null;
  error.value = ''; file.value = null;
  if (selected && (!selected.size || selected.size > MAX_ADB_KEY_SIZE)) { error.value = '私钥文件必须为 1 至 16384 字节'; input.value = ''; return; }
  file.value = selected;
}
function close(): void { if (!busy.value) emit('close'); }
async function upload(): Promise<void> {
  const selected = file.value; const current = state.value;
  if (!canImport.value || !selected || !current) return;
  await run(async () => {
    const result = await importAdbKey(name.value, selected);
    publish({ keys: [...current.keys, result.key], pendingApply: result.pendingApply });
    name.value = ''; file.value = null; if (fileInput.value) fileInput.value.value = '';
    message.value = '密钥已导入';
    publish(await listAdbKeys());
  });
}
async function remove(key: AdbKey): Promise<void> {
  const current = state.value;
  if (busy.value || key.builtin || !current || !window.confirm(`确定删除密钥「${key.name}」？`)) return;
  await run(async () => {
    const result = await deleteAdbKey(key.fingerprint);
    publish({ keys: current.keys.filter(item => item.fingerprint !== key.fingerprint), pendingApply: result.pendingApply });
    message.value = '密钥已删除'; publish(await listAdbKeys());
  });
}
async function apply(): Promise<void> {
  const current = state.value;
  if (busy.value || !current?.pendingApply || !window.confirm('应用密钥将重启 ADB Server，确定继续？')) return;
  await run(async () => {
    const result = await applyAdbKeys(); publish({ ...current, pendingApply: result.pendingApply });
    emit('applied'); message.value = '密钥已应用'; publish(await listAdbKeys());
  });
}
async function copyFingerprint(value: string): Promise<void> {
  try { await navigator.clipboard.writeText(value); message.value = '指纹已复制'; }
  catch { error.value = '无法访问剪贴板，请手动复制完整指纹'; }
}
onMounted(() => void load());
</script>
<template>
  <Teleport to="body">
    <div class="key-backdrop" @click.self="close" @keydown.esc="close">
      <section class="key-dialog" role="dialog" aria-modal="true" aria-labelledby="adb-key-title">
        <header><h2 id="adb-key-title">ADB 密钥管理</h2><button class="secondary" :disabled="busy" aria-label="关闭" @click="close">×</button></header>
        <div class="key-content">
          <p>管理服务器用于 Android 设备身份认证的私钥，无需绑定单台设备。</p>
          <div v-for="key in state?.keys ?? []" :key="key.fingerprint" class="key-item">
            <div class="key-info"><strong>{{ key.name }}</strong><p>{{ key.builtin ? '系统内置' : new Date(key.createdAt * 1000).toLocaleString() }}</p>
              <details><summary>SHA256：{{ key.fingerprint.slice(0, 12) }}…{{ key.fingerprint.slice(-4) }}</summary><code>{{ key.fingerprint }}</code><button class="secondary" :disabled="busy" @click="copyFingerprint(key.fingerprint)">复制指纹</button></details>
            </div><button v-if="!key.builtin" class="danger" :disabled="busy" @click="remove(key)">删除</button>
          </div>
          <p v-if="state && !state.keys.length">暂无密钥</p>
          <button v-if="!state && !busy" class="secondary" @click="load">重新读取</button>
          <form class="import-form" @submit.prevent="upload">
            <strong>导入 ADB 私钥</strong>
            <label>密钥名称<input v-model.trim="name" :disabled="busy || !state" placeholder="例如 Windows-PC" required /></label>
            <label>私钥文件<input ref="fileInput" type="file" :disabled="busy || !state" required @change="choose" /></label>
            <p>支持 adbkey、RSA PEM 私钥，最大 16 KB。重复密钥由服务器检测。</p>
            <button type="submit" :disabled="!canImport">导入密钥</button>
          </form>
          <p v-if="error" class="error" role="alert">{{ error }}</p><p v-if="message" class="success" role="status">{{ message }}</p>
          <p v-if="state?.pendingApply" class="warning">存在待应用变更。应用时将重启 ADB Server；正在使用设备时可能被拒绝。</p>
        </div>
        <footer><button class="secondary" :disabled="busy" @click="close">关闭</button><button :disabled="busy || !state?.pendingApply" @click="apply">{{ busy ? '处理中…' : '应用密钥' }}</button></footer>
      </section>
    </div>
  </Teleport>
</template>
<style scoped>
.key-backdrop{position:fixed;inset:0;z-index:1001;display:grid;place-items:center;padding:16px;background:#000a;backdrop-filter:blur(5px)}
.key-dialog{box-sizing:border-box;width:min(100%,600px);max-height:calc(100dvh - 32px);display:grid;grid-template-rows:auto minmax(0,1fr) auto;overflow:hidden;background:#171d28;color:#f4f6fb;border:1px solid #39465a;border-radius:16px;font:14px system-ui,sans-serif;box-shadow:0 24px 80px #0009}
header,footer{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:16px 20px}header{border-bottom:1px solid #303949}footer{justify-content:flex-end;border-top:1px solid #303949}h2{margin:0;font-size:18px}.key-content{display:grid;gap:12px;padding:20px;overflow:auto;min-height:0}.key-item{display:flex;align-items:center;gap:12px;padding:12px;border:1px solid #303949;border-radius:10px;background:#10151e}.key-info{flex:1;min-width:0;overflow-wrap:anywhere}.key-info p{margin:5px 0}details{font-size:12px;color:#9aa5b5}summary{cursor:pointer}code{display:block;overflow-wrap:anywhere;margin:8px 0}.import-form{display:grid;gap:10px;border-top:1px solid #303949;padding-top:14px}.import-form button{justify-self:end}label{display:grid;gap:7px}input{box-sizing:border-box;width:100%;min-width:0;padding:10px;border:1px solid #3b4658;border-radius:8px;background:#0f131b;color:#fff}p{margin:0;color:#9aa5b5;font-size:12px;line-height:1.5}button{padding:10px 14px;border:0;border-radius:8px;background:#2563eb;color:white;cursor:pointer;font-weight:600;flex-shrink:0}.secondary{background:#303949}.danger{background:#7f1d1d}.error{color:#f87171}.success{color:#86efac}.warning{color:#fbbf24}button:disabled{opacity:.45;cursor:not-allowed}
</style>
