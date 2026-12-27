<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { loadSystemSettings, saveSystemSettings, testSMTP, type SystemSettings } from '../api/settings';

const emit = defineEmits<{ close: []; saved: [] }>();
const defaults = (): SystemSettings => ({
  networkScanCIDR: '', networkScanPort: 5555,
  originCheckEnabled: true, allowedOrigins: [], videoTransport: 'websocket', defaultVideoQuality: '720p',
  registrationEnabled: true, registrationEmailVerification: true,
  smtpHost: '', smtpTLSServerName: '', smtpPort: 587, smtpUsername: '', smtpFrom: '',
  smtpPassword: '', smtpPasswordConfigured: false,
});
const settings = ref<SystemSettings>(defaults());
const originsText = ref('');
const testRecipient = ref('');
const loading = ref(false);
const error = ref('');
const message = ref('');
const initialSnapshot = ref('');

function currentSnapshot(): string {
  return JSON.stringify({
    ...settings.value,
    allowedOrigins: originsText.value.split(/\r?\n/).map(value => value.trim()).filter(Boolean),
  });
}
const hasChanges = computed(() => initialSnapshot.value !== '' && currentSnapshot() !== initialSnapshot.value);

function acceptCurrentAsSaved(): void {
  initialSnapshot.value = currentSnapshot();
}

function close(): void {
  if (hasChanges.value && !window.confirm('当前设置有尚未保存的修改，确定放弃并关闭吗？')) return;
  emit('close');
}

async function load(): Promise<void> {
  loading.value = true;
  error.value = '';
  message.value = '';
  try {
    settings.value = { ...defaults(), ...await loadSystemSettings() };
    originsText.value = settings.value.allowedOrigins.join('\n');
    settings.value.smtpPassword = '';
    acceptCurrentAsSaved();
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '读取系统设置失败';
  } finally {
    loading.value = false;
  }
}

function buildSettings(): SystemSettings {
  return {
    ...settings.value,
    allowedOrigins: originsText.value.split(/\r?\n/).map(value => value.trim()).filter(Boolean),
  };
}

async function persistSettings(): Promise<SystemSettings> {
  const latest = await loadSystemSettings();
  return saveSystemSettings({ ...buildSettings(), networkScanCIDR: latest.networkScanCIDR, networkScanPort: latest.networkScanPort });
}

async function save(closeAfterSave = true): Promise<void> {
  loading.value = true;
  error.value = '';
  message.value = '';
  try {
    settings.value = { ...defaults(), ...await persistSettings() };
    settings.value.smtpPassword = '';
    originsText.value = settings.value.allowedOrigins.join('\n');
    acceptCurrentAsSaved();
    message.value = '设置已保存。SMTP 密码不会回传，留空表示保留现有密码。';
    emit('saved');
    if (closeAfterSave) emit('close');
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '保存系统设置失败';
  } finally {
    loading.value = false;
  }
}

async function sendTest(): Promise<void> {
  if (!testRecipient.value.trim()) return;
  loading.value = true;
  error.value = '';
  message.value = '';
  try {
    // 测试前先提交当前 SMTP 配置，避免用旧配置测试；测试本身不关闭面板。
    settings.value = { ...defaults(), ...await persistSettings() };
    settings.value.smtpPassword = '';
    originsText.value = settings.value.allowedOrigins.join('\n');
    acceptCurrentAsSaved();
    emit('saved');
    await testSMTP(testRecipient.value.trim());
    message.value = '测试邮件发送成功。';
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : 'SMTP 测试失败';
  } finally {
    loading.value = false;
  }
}

onMounted(() => void load());
</script>

<template>
  <section class="admin-settings" role="dialog" aria-modal="true" aria-label="管理员系统设置">
    <header class="settings-header">
      <h2>系统设置</h2>
      <span v-if="hasChanges" class="dirty-indicator">有未保存修改</span>
    </header>

    <div class="settings-content">
      <h3>访问与传输</h3>
      <label class="switch-row"><span>启用 Origin 校验</span><input v-model="settings.originCheckEnabled" type="checkbox" /></label>
      <label>允许的 Origin（每行一个）<textarea v-model="originsText" rows="3" placeholder="https://remote.example.com" /></label>
      <label>视频传输方式<select v-model="settings.videoTransport"><option value="websocket">WebSocket（默认）</option><option value="webrtc">WebRTC</option></select></label>
      <label>系统默认推荐画质<select v-model="settings.defaultVideoQuality"><option value="480p">流畅 · 480p</option><option value="720p">均衡 · 720p</option><option value="1080p">高清 · 1080p</option><option value="original">原始分辨率</option></select></label>
      <p class="hint">用户未设置个人画质时使用此档位；用户个人画质仍受管理员为该用户配置的设备画质上限约束。</p>

      <h3>用户注册</h3>
      <label class="switch-row"><span>允许普通用户自主注册</span><input v-model="settings.registrationEnabled" type="checkbox" /></label>
      <label class="switch-row"><span>启用邮箱验证码（自主注册 / 修改密码）</span><input v-model="settings.registrationEmailVerification" type="checkbox" /></label>
      <p class="hint">开启后，自主注册需要验证邮箱，普通用户修改密码也需要邮箱验证码。管理员直接创建用户不发送验证码，但邮箱为必填。</p>

      <h3>SMTP 邮件服务</h3>
      <label>SMTP_HOST<input v-model.trim="settings.smtpHost" placeholder="smtp.example.com" /></label>
      <label>SMTP_TLS_SERVER_NAME<input v-model.trim="settings.smtpTLSServerName" placeholder="留空时使用 SMTP_HOST" /></label>
      <label>SMTP_PORT<input v-model.number="settings.smtpPort" type="number" min="1" max="65535" /></label>
      <label>SMTP_USERNAME<input v-model.trim="settings.smtpUsername" placeholder="noreply@example.com" /></label>
      <label>SMTP_PASSWORD<input v-model="settings.smtpPassword" type="password" autocomplete="new-password" :placeholder="settings.smtpPasswordConfigured ? '已配置，留空表示不修改' : '请输入 SMTP 密码'" /></label>
      <label>SMTP_FROM<input v-model.trim="settings.smtpFrom" placeholder="noreply@example.com" /></label>
      <p class="hint">SMTP 密码在数据库中加密保存，读取配置时不会返回明文。TLS Server Name 留空时使用 SMTP_HOST。</p>
      <label class="test-recipient">测试收件邮箱
        <div class="test-recipient-row">
          <input v-model.trim="testRecipient" type="email" placeholder="test@example.com" />
          <button type="button" class="secondary test-button" :disabled="loading || !testRecipient.trim()" @click="sendTest">发送测试邮件</button>
        </div>
      </label>

      <p v-if="error" class="error" role="alert">{{ error }}</p>
      <p v-if="message" class="success" role="status">{{ message }}</p>
      <p v-if="loading" class="processing">处理中…</p>
    </div>

    <footer class="settings-footer">
      <button type="button" class="secondary" :disabled="loading" @click="close">关闭</button>
      <button type="button" :disabled="loading || !hasChanges" @click="save()">保存设置</button>
    </footer>
  </section>
</template>

<style scoped>
.admin-settings {
  position: fixed;
  z-index: 1000;
  right: 16px;
  top: 16px;
  width: min(500px, calc(100vw - 32px));
  height: min(820px, calc(100dvh - 32px));
  display: grid;
  grid-template-rows: auto minmax(0, 1fr) auto;
  overflow: hidden;
  border: 1px solid #444;
  border-radius: 14px;
  background: #171717;
  color: #f5f5f5;
  box-shadow: 0 12px 48px #0009;
  font: 14px system-ui, sans-serif;
}
.settings-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 18px 20px;
  border-bottom: 1px solid #ffffff18;
}
h2 { margin: 0; font-size: 18px; }
.dirty-indicator { color: #fbbf24; font-size: 12px; }
.settings-content {
  min-height: 0;
  overflow-y: auto;
  overscroll-behavior: contain;
  display: grid;
  align-content: start;
  gap: 12px;
  padding: 18px 20px;
}
h3 { margin: 10px 0 0; font-size: 14px; color: #93c5fd; }
.admin-settings label { display: grid; gap: 7px; font-size: 13px; }
.admin-settings input:not([type=checkbox]), textarea, select {
  width: 100%;
  min-width: 0;
  box-sizing: border-box;
  padding: 10px;
  border: 1px solid #555;
  border-radius: 7px;
  background: #252525;
  color: inherit;
}
.switch-row { display: flex !important; align-items: center; justify-content: space-between; }
.test-recipient-row { display: flex; align-items: center; gap: 8px; }
.test-recipient-row input { flex: 1; }
.admin-settings button {
  flex: 0 0 auto;
  padding: 9px 13px;
  border: 0;
  border-radius: 7px;
  background: #2563eb;
  color: white;
  cursor: pointer;
  white-space: nowrap;
}
.admin-settings button:disabled { opacity: .5; cursor: not-allowed; }
.secondary { background: #444 !important; }
.settings-footer {
  position: relative;
  z-index: 1;
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  padding: 12px 20px max(12px, env(safe-area-inset-bottom));
  border-top: 1px solid #ffffff20;
  background: #1d1d1d;
  box-shadow: 0 -8px 20px #0003;
}
.hint { margin: 0; color: #aaa; font-size: 12px; line-height: 1.5; }
.error { margin: 0; color: #f87171; }
.success { margin: 0; color: #4ade80; }
.processing { margin: 0; color: #aaa; }
@media (max-width: 600px) {
  .admin-settings {
    inset: max(8px, env(safe-area-inset-top)) 8px max(8px, env(safe-area-inset-bottom));
    width: auto;
    height: auto;
    max-height: none;
    border-radius: 12px;
  }
  .settings-header { padding: 14px 16px; }
  .settings-content { padding: 14px 16px; }
  .settings-footer { padding: 10px 16px max(10px, env(safe-area-inset-bottom)); }
  .test-recipient-row { align-items: stretch; }
  .test-button { white-space: normal !important; }
}
</style>
