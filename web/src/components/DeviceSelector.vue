<script setup lang="ts">
import { onMounted, onBeforeUnmount, ref } from 'vue';
import { listMyDevices, setDefaultDevice, getMyDeviceVideoQuality, setMyDeviceVideoQuality, VIDEO_QUALITY_OPTIONS, type AndroidDevice, type DeviceVideoQuality } from '../api/devices';
import { getAuthOptions, sendPasswordCode, changePassword } from '../api/auth';
const props = defineProps<{ username: string; defaultDeviceId: string }>();
const emit = defineEmits<{ select: [serial: string]; logout: [] }>();
const devices = ref<AndroidDevice[]>([]); const qualitySettings = ref<Record<string, DeviceVideoQuality>>({}); const qualitySaving = ref<Record<string, boolean>>({}); let refreshTimer: number | undefined; let loadingRequest = false; const defaultId = ref(props.defaultDeviceId); const loading = ref(true); const error = ref(''); const saving = ref(false); const showPassword = ref(false); const verificationRequired=ref(false); const currentPassword=ref(''); const newPassword=ref(''); const code=ref(''); const passwordMessage=ref('');
async function load(silent = false) {
  if (loadingRequest) return;
  loadingRequest = true;
  if (!silent) loading.value = true;
  try {
    const result = await listMyDevices();
    devices.value = result.devices;
    defaultId.value = result.defaultDeviceId || '';
    const devicesNeedingQuality = silent
      ? result.devices.filter(device => !qualitySettings.value[device.serial])
      : result.devices;
    const qualityEntries = await Promise.all(devicesNeedingQuality.map(async device =>
      [device.serial, await getMyDeviceVideoQuality(device.serial)] as const,
    ));
    qualitySettings.value = { ...qualitySettings.value, ...Object.fromEntries(qualityEntries) };
    error.value = '';
  } catch (e) {
    if (!silent) error.value = e instanceof Error ? e.message : '读取设备失败';
  } finally {
    loadingRequest = false;
    loading.value = false;
  }
}
async function saveQuality(device: AndroidDevice): Promise<void> {
  const deviceId = device.serial;
  const value = qualitySettings.value[deviceId]?.preferredQuality || '';
  if (qualitySaving.value[deviceId]) return;
  qualitySaving.value = { ...qualitySaving.value, [deviceId]: true };
  error.value = '';
  try {
    await setMyDeviceVideoQuality(deviceId, value);
    const current = qualitySettings.value[deviceId];
    qualitySettings.value = { ...qualitySettings.value, [deviceId]: { ...current, preferredQuality: value } };
  } catch (e) {
    error.value = e instanceof Error ? e.message : '保存画质偏好失败';
  } finally {
    qualitySaving.value = { ...qualitySaving.value, [deviceId]: false };
  }
}
async function makeDefault(serial:string){saving.value=true;error.value='';try{await setDefaultDevice(serial);defaultId.value=serial;}catch(e){error.value=e instanceof Error?e.message:'设置默认设备失败';}finally{saving.value=false;}}
async function requestPasswordCode(){saving.value=true;error.value='';passwordMessage.value='';try{await sendPasswordCode();passwordMessage.value='验证码已发送到账号邮箱。';}catch(e){error.value=e instanceof Error?e.message:'发送验证码失败';}finally{saving.value=false;}}
async function submitPasswordChange(){saving.value=true;error.value='';passwordMessage.value='';try{await changePassword(currentPassword.value,newPassword.value,code.value);currentPassword.value='';newPassword.value='';code.value='';passwordMessage.value='密码修改成功。';}catch(e){error.value=e instanceof Error?e.message:'修改密码失败';}finally{saving.value=false;}}
async function clearDefault(){saving.value=true;try{await setDefaultDevice('');defaultId.value='';}catch(e){error.value=e instanceof Error?e.message:'取消默认设备失败';}finally{saving.value=false;}}
onMounted(() => {
  void getAuthOptions().then(v=>verificationRequired.value=v.emailVerificationRequired).catch(()=>{});
  void load();
  refreshTimer = window.setInterval(() => void load(true), 3000);
});
onBeforeUnmount(() => {
  if (refreshTimer !== undefined) window.clearInterval(refreshTimer);
});
</script>
<template><main class="page"><header><div><p class="eyebrow">REMOTE ANDROID</p><h1>我的设备</h1><p class="muted">你好，{{ username }}。选择一台已授权设备开始操作。</p><p class="muted">设备状态每 3 秒自动刷新。</p></div><div class="header-actions"><button class="secondary" @click="load()" :disabled="loading">刷新</button><button class="secondary" @click="showPassword=!showPassword">修改密码</button><button class="secondary" @click="emit('logout')">退出登录</button></div></header>
  <p v-if="loading" class="muted">正在读取设备…</p><p v-else-if="!devices.length" class="empty">当前没有已授权或在线的设备，请联系管理员分配设备。</p>
  <section v-for="device in devices" :key="device.serial" class="device-card"><div class="device-main"><div class="device-icon">▣</div><div><h2>{{ device.model || device.product || 'Android 设备' }}</h2><p class="muted">{{ device.state === 'device' ? '可用设备' : '设备暂不可用' }}</p></div><span class="state" :class="{online:device.state==='device'}">{{ device.state==='device'?'在线':device.state==='unauthorized'?'待授权':'离线' }}</span></div><div class="quality-row">
    <label>个人画质
      <select v-if="qualitySettings[device.serial]" v-model="qualitySettings[device.serial].preferredQuality">
        <option v-for="option in VIDEO_QUALITY_OPTIONS" :key="option.value" :value="option.value" :disabled="option.value !== '' && VIDEO_QUALITY_OPTIONS.findIndex(x => x.value === option.value) > VIDEO_QUALITY_OPTIONS.findIndex(x => x.value === qualitySettings[device.serial]?.maxQuality)">{{ option.label }}</option>
      </select>
    </label>
    <span>最高权限：{{ VIDEO_QUALITY_OPTIONS.find(x => x.value === qualitySettings[device.serial]?.maxQuality)?.label || '高清 · 1080p' }}</span>
    <button class="secondary" @click="saveQuality(device)" :disabled="saving || qualitySaving[device.serial] || !qualitySettings[device.serial]">{{ qualitySaving[device.serial] ? '保存中…' : '保存画质' }}</button>
  </div>
  <div class="device-actions"><button @click="emit('select',device.serial)" :disabled="device.state!=='device'">进入设备</button><button class="secondary" @click="makeDefault(device.serial)" :disabled="saving || device.state!=='device' || defaultId===device.serial">{{ defaultId===device.serial?'默认设备':'设为默认设备' }}</button></div></section>
  <div v-if="defaultId" class="default-row"><span>当前默认设备：{{ defaultId }}</span><button class="link" @click="clearDefault" :disabled="saving">取消默认设备</button></div><p v-if="error" class="error">{{ error }}</p>
</main></template>
<style scoped>
.page{min-height:100dvh;background:#0b0d12;color:#f4f6fb;padding:clamp(20px,5vw,56px);font-family:system-ui,sans-serif}.header-actions{display:flex;gap:8px}header{display:flex;justify-content:space-between;align-items:flex-start;gap:20px;margin:0 auto 30px;max-width:900px}.eyebrow{color:#8b9bb4;font-size:11px;letter-spacing:.16em}h1{font-size:30px;margin:8px 0}.muted{color:#9aa5b5;font-size:13px}.device-card,.empty{max-width:900px;margin:12px auto;padding:20px;background:#171b24;border:1px solid #2a3240;border-radius:14px}.device-main{display:flex;align-items:center;gap:14px}.device-icon{width:42px;height:42px;display:grid;place-items:center;background:#26344c;border-radius:10px;font-size:22px}.device-main h2{font-size:16px;margin:0 0 4px}.device-main p{margin:0}.state{margin-left:auto;color:#fbbf24;font-size:12px}.state.online{color:#4ade80}.quality-row{display:flex;align-items:end;gap:10px;flex-wrap:wrap;margin-top:16px;padding-top:13px;border-top:1px solid #2a3240}.quality-row label{display:grid;gap:6px;min-width:180px;font-size:12px;color:#cbd5e1}.quality-row select{padding:9px;border:1px solid #3b4658;border-radius:8px;background:#0f131b;color:#fff}.quality-row span{font-size:11px;color:#9aa5b5;margin-bottom:9px}.device-actions{display:flex;justify-content:flex-end;gap:9px;margin-top:18px}button{border:0;border-radius:8px;padding:10px 14px;background:#2563eb;color:white;font-weight:600;cursor:pointer}button:disabled{opacity:.45;cursor:not-allowed}.secondary{background:#303949;color:#e5eaf2}.default-row{max-width:900px;margin:18px auto;display:flex;justify-content:space-between;color:#aeb8c8;font-size:13px}.link{background:transparent;color:#93b4ff;padding:0}.error{max-width:900px;margin:12px auto;color:#f87171}.success{color:#4ade80}.password-panel{max-width:900px;margin:18px auto;padding:18px;background:#171b24;border:1px solid #2a3240;border-radius:14px;display:grid;gap:12px}.password-panel label{display:grid;gap:6px;font-size:13px}.password-panel input{padding:10px;border:1px solid #3b4658;border-radius:8px;background:#0f131b;color:#fff}.code-row{display:flex;gap:8px}.code-row input{flex:1;min-width:0}
</style>
