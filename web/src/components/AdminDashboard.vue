<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue';
import AdminDeviceCard from './AdminDeviceCard.vue';
import { deviceStatus, deviceTone } from '../utils/deviceDisplay';
import AdbKeyManager from './AdbKeyManager.vue';
import { listAdbKeys, type AdbKeyState } from '../api/adbKeys';
import AdminSettings from './AdminSettings.vue';
import NetworkDiscoverySettings from './NetworkDiscoverySettings.vue';
import { loadSystemSettings, type SystemSettings } from '../api/settings';
import {
  setDeviceIgnored,
  type AdminDevice,
  createUser,
  enableTCPADB,
  listAdminDevices,
  listUsers,
  scanAdminDevices,
  setUserDevices,
  setUserActive,
  setUserDeviceMaxQuality,
  getUserDeviceMaxQuality,
  VIDEO_QUALITY_OPTIONS,
  getDeviceSecurity,
  updateUnlockPolicy,
  type UnlockMode,
  setDevicePIN,
  clearDevicePIN,
  setDeviceAutoUnlock,
  listUnlockStrategies,
  setDeviceUnlockStrategy,
  type UnlockStrategy,
  type DeviceSecurityStatus,
  type AdminUser,
  type AndroidDevice,
} from '../api/devices';

const props = defineProps<{ username: string }>();
const emit = defineEmits<{ logout: []; select: [serial: string] }>();

const devices = ref<AdminDevice[]>([]);
const ignoredExpanded = ref(false);
const deviceGroups = computed(() => [
  { ignored: false, devices: devices.value.filter(device => !device.ignored) },
  { ignored: true, devices: devices.value.filter(device => device.ignored) },
]);
const users = ref<AdminUser[]>([]);
const systemSettings = ref<SystemSettings | null>(null);
const showNetworkSettings = ref(false);
const showAdbKeys = ref(false);
const adbKeys = ref<AdbKeyState | null>(null);
const adbKeySummaryError = ref(false);
const adbKeyCounts = computed(() => {
  const keys = adbKeys.value?.keys ?? [];
  const builtin = keys.filter(key => key.builtin).length;
  return { builtin, imported: keys.length - builtin };
});
let adbKeyRevision = 0;
function updateAdbKeys(value: AdbKeyState): void {
  ++adbKeyRevision;
  adbKeys.value = value;
  adbKeySummaryError.value = false;
}
async function refreshAdbKeys(): Promise<void> {
  const revision = ++adbKeyRevision;
  try {
    const value = await listAdbKeys();
    if (!disposed && revision === adbKeyRevision) updateAdbKeys(value);
  } catch { if (!disposed && revision === adbKeyRevision) adbKeySummaryError.value = true; }
}
function adbKeysApplied(): void {
  void refreshDevices(true).catch(cause => { error.value = cause instanceof Error ? cause.message : String(cause); });
}
let refreshTimer: ReturnType<typeof setInterval> | undefined;
let refreshingDevices = false;
let disposed = false;
let deviceRevision = 0;

async function refreshSettings(): Promise<void> {
  systemSettings.value = await loadSystemSettings();
}

function networkSettingsSaved(value: SystemSettings): void {
  systemSettings.value = value;
  message.value = '网络扫描配置已保存';
  showNetworkSettings.value = false;
}

const selected = ref<Record<number, string[]>>({});
const email = ref('');
const username = ref('');
const password = ref('');
const showCreateUser = ref(false);
const expandedUsers = ref<number[]>([]);
const searchQuery = ref('');
const loading = ref(false);
const error = ref('');
const message = ref('');
const showSettings = ref(false);
const deviceSecurity = ref<Record<string, DeviceSecurityStatus>>({});
const unlockStrategies = ref<UnlockStrategy[]>([]);
const devicePINInputs = ref<Record<string, string>>({});
const securityDialogDevice = ref<AndroidDevice | null>(null);
const selectedUnlockStrategy = computed(() => {
  const device = securityDialogDevice.value;
  if (!device) return null;

  const strategyId = deviceSecurity.value[device.serial]?.strategyId || 'auto';
  return unlockStrategies.value.find(item => item.id === strategyId) ?? null;
});
const securityLoading = ref<Record<string, boolean>>({});
const maxQuality = ref<Record<string, string>>({});
const qualitySaving = ref<Record<string, boolean>>({});


const activeUserCount = computed(() => users.value.filter(user => user.active).length);
const disabledUserCount = computed(() => users.value.length - activeUserCount.value);
const filteredUsers = computed(() => {
  const query = searchQuery.value.trim().toLocaleLowerCase();
  if (!query) return users.value;
  return users.value.filter(user =>
    [user.username, user.email, String(user.id)].some(value =>
      String(value || '').toLocaleLowerCase().includes(query),
    ),
  );
});

async function load(): Promise<void> {
  ++deviceRevision;
  loading.value = true;
  error.value = '';
  try {
    const [nextDevices, nextUsers, strategyResult] = await Promise.all([
      listAdminDevices(), listUsers(), listUnlockStrategies(), refreshSettings(),
    ]);
    devices.value = nextDevices;
    users.value = nextUsers;
    unlockStrategies.value = strategyResult.strategies;
    selected.value = Object.fromEntries(nextUsers.map(user => [user.id, [...user.devices]]));
    const qualityEntries = await Promise.all(nextUsers.flatMap(user => user.devices.map(async deviceId =>
      [`${user.id}:${deviceId}`, (await getUserDeviceMaxQuality(user.id, deviceId)).maxQuality] as const,
    )));
    maxQuality.value = Object.fromEntries(qualityEntries);
    const verifiedDevices = nextDevices.filter(device => device.identityVerified);
    const securityEntries = await Promise.all(verifiedDevices.map(async device =>
      [device.serial, await getDeviceSecurity(device.serial)] as const,
    ));
    deviceSecurity.value = Object.fromEntries(securityEntries);
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '读取管理数据失败';
  } finally {
    loading.value = false;
  }
}

// Refresh only device data; never overwrite unsaved user authorization edits.
async function refreshDevices(force = false): Promise<void> {
  if (!force && (refreshingDevices || loading.value || securityDialogDevice.value || Object.values(securityLoading.value).some(Boolean))) return;
  const revision = ++deviceRevision;
  refreshingDevices = true;
  try {
    const next = await listAdminDevices();
    const missing = next.filter(device => device.identityVerified && !deviceSecurity.value[device.serial]);
    const entries = await Promise.allSettled(missing.map(async device =>
      [device.serial, await getDeviceSecurity(device.serial)] as const,
    ));
    if (disposed || revision !== deviceRevision || (!force && loading.value)) return;
    devices.value = next;
    for (const entry of entries) {
      if (entry.status === 'fulfilled' && !deviceSecurity.value[entry.value[0]]) {
        deviceSecurity.value[entry.value[0]] = entry.value[1];
      }
    }
  } finally {
    refreshingDevices = false;
  }
}

async function toggleDeviceIgnored(device: AdminDevice): Promise<void> {
  if (loading.value) return;
  loading.value = true;
  ++deviceRevision; // Invalidate any device refresh started before the write.
  error.value = '';
  message.value = '';
  try {
    const result = await setDeviceIgnored(device.serial, !device.ignored);
    if (disposed) return;
    devices.value = devices.value.map(item => item.serial === result.deviceId
      ? { ...item, ignored: result.ignored } : item);
    message.value = result.ignored ? '设备已移入已忽略区域' : '已取消忽略设备';
    if (!devices.value.some(item => item.ignored)) ignoredExpanded.value = false;
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '保存设备展示配置失败';
  } finally {
    loading.value = false;
  }
}

async function scanDevices(): Promise<void> {
  if (loading.value) return;
  loading.value = true;
  error.value = '';
  message.value = '';
  try {
    await scanAdminDevices();
    await refreshDevices(true);
    message.value = systemSettings.value?.networkScanCIDR
      ? '已刷新设备列表，并请求网络扫描' : '设备列表已刷新';
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '扫描设备失败';
  } finally {
    loading.value = false;
  }
}

async function enableTCP(device: AndroidDevice): Promise<void> {
  loading.value = true;
  error.value = '';
  message.value = '';
  try {
    if (!device.usbSerial || device.connectionType !== 'usb' || !['device', 'identity_unverified'].includes(device.state)) {
      throw new Error('只有已授权且在线的 USB 连接才能启用 TCP ADB');
    }
    if (!systemSettings.value) throw new Error('尚未读取扫描端口配置');
    const result = await enableTCPADB(device.usbSerial, systemSettings.value.networkScanPort);
    message.value = `已启用无线 ADB：${result.tcpSerial}，后端将自动重连`;
    await load();
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '启用 TCP ADB 失败';
  } finally {
    loading.value = false;
  }
}

async function addUser(): Promise<void> {
  if (loading.value) return;
  loading.value = true;
  error.value = '';
  message.value = '';
  try {
    await createUser(email.value.trim(), username.value.trim(), password.value);
    email.value = '';
    username.value = '';
    password.value = '';
    showCreateUser.value = false;
    message.value = '用户创建成功';
    await load();
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '创建用户失败';
  } finally {
    loading.value = false;
  }
}

async function toggleUserActive(user: AdminUser): Promise<void> {
  if (loading.value) return;
  const nextActive = !user.active;
  const label = user.username || user.email;
  const prompt = nextActive
    ? `确定启用用户“${label}”吗？启用后该用户可以重新登录。`
    : `确定禁用用户“${label}”吗？禁用后该用户将无法登录，已有登录会话也会立即失效。`;
  if (!window.confirm(prompt)) return;

  loading.value = true;
  error.value = '';
  message.value = '';
  try {
    await setUserActive(user.id, nextActive);
    message.value = nextActive ? `已启用用户 ${label}` : `已禁用用户 ${label}`;
    await load();
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : (nextActive ? '启用用户失败' : '禁用用户失败');
  } finally {
    loading.value = false;
  }
}


async function changeUnlockPolicy(id: string, mode: UnlockMode | 'resume'): Promise<void> {
  if (securityLoading.value[id]) return;
  if (mode === 'resume' && !window.confirm('请先检查手机和 PIN，确认没有残留输入或系统锁定。恢复后，当前投屏可能立即触发解锁。')) return;
  securityLoading.value[id] = true;
  error.value = message.value = '';
  try {
    deviceSecurity.value[id] = await updateUnlockPolicy(id, mode);
    message.value = mode === 'resume' ? '已解除暂停' : '触发模式已更新';
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '更新失败';
  } finally {
    securityLoading.value[id] = false;
  }
}

const dialogSecurity = computed(() => deviceSecurity.value[securityDialogDevice.value?.serial || '']);

async function openDeviceSecurity(device: AndroidDevice): Promise<void> {
  error.value = '';
  message.value = '';
  securityDialogDevice.value = device;
  devicePINInputs.value[device.serial] = '';
  securityLoading.value[device.serial] = true;
  try {
    deviceSecurity.value[device.serial] = await getDeviceSecurity(device.serial);
  } catch {
    error.value = '读取最新解锁状态失败，请重新打开设置';
  } finally {
    securityLoading.value[device.serial] = false;
  }
}

function closeDeviceSecurity(): void {
  const deviceID = securityDialogDevice.value?.serial;
  if (deviceID) devicePINInputs.value[deviceID] = '';
  securityDialogDevice.value = null;
}

async function saveDevicePIN(device: AndroidDevice): Promise<void> {
  const deviceID = device.serial;
  const pin = (devicePINInputs.value[deviceID] || '').trim();
  if (!/^\d{4,16}$/.test(pin)) {
    error.value = 'PIN 必须为 4 到 16 位数字';
    return;
  }
  if (securityLoading.value[deviceID]) return;

  securityLoading.value = { ...securityLoading.value, [deviceID]: true };
  error.value = '';
  message.value = '';
  try {
    await setDevicePIN(deviceID, pin);
    deviceSecurity.value[deviceID] = await getDeviceSecurity(deviceID);
    devicePINInputs.value[deviceID] = '';
    message.value = `已保存 ${device.model || device.product || '设备'} 的 PIN，请重新启用自动解锁`;
    // Keep the dialog open so automatic unlock can be enabled immediately.
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '保存设备 PIN 失败';
  } finally {
    securityLoading.value = { ...securityLoading.value, [deviceID]: false };
  }
}

async function removeDevicePIN(device: AndroidDevice): Promise<void> {
  const deviceID = device.serial;
  if (!window.confirm('确定清除该设备保存的 PIN 吗？清除后会同时关闭自动解锁。')) return;
  if (securityLoading.value[deviceID]) return;

  securityLoading.value = { ...securityLoading.value, [deviceID]: true };
  error.value = '';
  message.value = '';
  try {
    await clearDevicePIN(deviceID);
    devicePINInputs.value[deviceID] = '';
    message.value = '设备 PIN 已清除';
    await load();
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '清除设备 PIN 失败';
  } finally {
    securityLoading.value = { ...securityLoading.value, [deviceID]: false };
  }
}

async function changeDeviceUnlockStrategy(device: AndroidDevice, strategyId: string): Promise<void> {
  const deviceID = device.serial;
  if (!strategyId || securityLoading.value[deviceID]) return;
  securityLoading.value = { ...securityLoading.value, [deviceID]: true };
  error.value = '';
  message.value = '';
  try {
    const result = await setDeviceUnlockStrategy(deviceID, strategyId);
    deviceSecurity.value = {
      ...deviceSecurity.value,
      [deviceID]: {
        ...deviceSecurity.value[deviceID],
        deviceId: deviceID,
        strategyId: result.strategyId,
        pinConfigured: deviceSecurity.value[deviceID]?.pinConfigured || false,
        autoUnlock: deviceSecurity.value[deviceID]?.autoUnlock || false,
      },
    };
    const selectedStrategy = unlockStrategies.value.find(item => item.id === result.strategyId);
    message.value = `已将 ${device.model || device.product || '设备'} 的解锁策略设置为 ${selectedStrategy?.name || result.strategyId}`;
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '更新设备解锁策略失败';
  } finally {
    securityLoading.value = { ...securityLoading.value, [deviceID]: false };
  }
}

async function changeAutoUnlock(device: AndroidDevice, enabled: boolean): Promise<void> {
  const deviceID = device.serial;
  if (securityLoading.value[deviceID]) return;
  securityLoading.value = { ...securityLoading.value, [deviceID]: true };
  error.value = '';
  message.value = '';
  try {
    await setDeviceAutoUnlock(deviceID, enabled);
    deviceSecurity.value = {
      ...deviceSecurity.value,
      [deviceID]: {
        ...deviceSecurity.value[deviceID],
        deviceId: deviceID,
        strategyId: deviceSecurity.value[deviceID]?.strategyId || 'auto',
        autoUnlock: enabled,
        pinConfigured: true,
      },
    };
    message.value = enabled ? '已启用该设备的自动解锁配置' : '已关闭该设备的自动解锁配置';
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '更新自动解锁配置失败';
  } finally {
    securityLoading.value = { ...securityLoading.value, [deviceID]: false };
  }
}

function selectedDevices(user: AdminUser): string[] {
  return selected.value[user.id] || [];
}

function hasDeviceChanges(user: AdminUser): boolean {
  const current = [...selectedDevices(user)].sort();
  const original = [...user.devices].sort();
  return current.length !== original.length || current.some((serial, index) => serial !== original[index]);
}

async function saveDevices(user: AdminUser): Promise<void> {
  if (loading.value || !hasDeviceChanges(user)) return;
  loading.value = true;
  error.value = '';
  message.value = '';
  try {
    await setUserDevices(user.id, selectedDevices(user));
    message.value = `已更新 ${user.username || user.email} 的设备权限`;
    await load();
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '保存设备权限失败';
  } finally {
    loading.value = false;
  }
}

async function saveMaxQuality(user: AdminUser, deviceId: string): Promise<void> {
  const key = `${user.id}:${deviceId}`;
  const value = maxQuality.value[key] || '1080p';
  if (qualitySaving.value[key]) return;
  qualitySaving.value = { ...qualitySaving.value, [key]: true };
  error.value = ''; message.value = '';
  try {
    await setUserDeviceMaxQuality(user.id, deviceId, value);
    message.value = `已设置 ${user.username || user.email} 在该设备上的最高画质：${value}`;
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '保存最高画质失败';
  } finally {
    qualitySaving.value = { ...qualitySaving.value, [key]: false };
  }
}

function toggleUserDevices(userId: number): void {
  expandedUsers.value = expandedUsers.value.includes(userId)
    ? expandedUsers.value.filter(id => id !== userId)
    : [...expandedUsers.value, userId];
}

function userInitial(user: AdminUser): string {
  return (user.username || user.email || 'U').trim().charAt(0).toUpperCase();
}

onMounted(() => {
  void load();
  void refreshAdbKeys();
  refreshTimer = setInterval(() => {
    if (!document.hidden) void refreshDevices().catch(() => { /* Retry on next tick. */ });
  }, 3000);
});
onUnmounted(() => {
  disposed = true;
  ++deviceRevision;
  if (refreshTimer !== undefined) clearInterval(refreshTimer);
});
</script>

<template>
  <main class="admin-page">
    <header class="page-header">
      <div>
        <p class="eyebrow">REMOTE ANDROID / ADMIN</p>
        <h1>管理员工作台</h1>
        <p class="muted">你好，{{ props.username }}。在这里管理用户、设备授权和系统设置。</p>
      </div>
      <div class="header-actions">
        <button class="secondary" type="button"  :disabled="showNetworkSettings || showAdbKeys || !!securityDialogDevice" @click="showSettings = true">系统设置</button>
        <button class="secondary" type="button" @click="emit('logout')">退出登录</button>
      </div>
    </header>

    <section class="panel">
      <div class="device-section-header">
        <h2 class="device-section-title">用户与设备</h2>
        <div class="device-section-info">
          <div class="device-section-row">
            <span v-if="systemSettings?.networkScanCIDR" class="device-summary-text" title="扫描网段及端口">{{ systemSettings.networkScanCIDR }} · {{ systemSettings.networkScanPort }}</span>
            <span v-else class="muted">{{ systemSettings ? '网络扫描未启用' : '—' }}</span>
            <button class="secondary compact-config-button" type="button" :disabled="loading || showSettings || showAdbKeys || !!securityDialogDevice" @click="showNetworkSettings = true">扫描配置</button>
          </div>
          <div class="device-section-row">
            <span v-if="adbKeys" class="device-summary-text">系统密钥：{{ adbKeyCounts.builtin }} 个　导入密钥：{{ adbKeyCounts.imported }} 个</span>
            <span v-else class="muted">{{ adbKeySummaryError ? '密钥读取失败' : '正在读取密钥…' }}</span>
            <button class="secondary compact-config-button" type="button" :disabled="loading || showSettings || showNetworkSettings || !!securityDialogDevice" @click="showAdbKeys = true">密钥管理</button>
            <span v-if="adbKeys?.pendingApply" class="tone-warning" role="status">待应用</span>
          </div>
        </div>
        <button class="secondary device-scan-button" type="button" @click="scanDevices" :disabled="loading">
          {{ loading ? '处理中…' : '扫描' }}
        </button>
      </div>

      <div v-if="!devices.length" class="empty-state">
        <strong>暂未检测到 Android 设备</strong>
        <span>连接设备并允许 USB 调试后，点击「扫描」。</span>
      </div>

      <template v-for="group in deviceGroups" :key="group.ignored ? 'ignored' : 'normal'">
        <section v-if="!group.ignored || group.devices.length" :class="{ 'ignored-section': group.ignored }">
          <button v-if="group.ignored" class="secondary ignored-toggle" type="button" :aria-expanded="ignoredExpanded" @click="ignoredExpanded = !ignoredExpanded">
            <span>已忽略设备（{{ group.devices.length }}）</span>
            <span>{{ ignoredExpanded ? '收起 ▴' : '展开 ▾' }}</span>
          </button>
          <div v-show="!group.ignored || ignoredExpanded">
            <AdminDeviceCard v-for="device in group.devices" :key="device.serial"
              :device="device" :security="deviceSecurity[device.serial]" :unlock-strategies="unlockStrategies"
              :loading="loading" :tcp-configured="!!systemSettings"
              @security="openDeviceSecurity" @select="emit('select', $event)" @enable-tcp="enableTCP" @toggle-ignore="toggleDeviceIgnored" />
          </div>
        </section>
      </template>
    </section>

    <Teleport to="body">
      <div v-if="securityDialogDevice" class="security-dialog-backdrop" @click.self="closeDeviceSecurity" @keydown.esc="closeDeviceSecurity">
        <section class="security-dialog" role="dialog" aria-modal="true" aria-labelledby="security-dialog-title">
          <header class="security-dialog-header">
            <div>
              <h2 id="security-dialog-title">设备安全设置</h2>
              <p class="muted">{{ securityDialogDevice.model || securityDialogDevice.product || 'Android 设备' }} · {{ securityDialogDevice.serial }}</p>
            </div>
            <button class="dialog-close" type="button" aria-label="关闭" @click="closeDeviceSecurity">×</button>
          </header>
          <label class="device-strategy-field">
            <span>自动解锁策略</span>
            <select
              :value="deviceSecurity[securityDialogDevice.serial]?.strategyId || 'auto'"
              :disabled="securityLoading[securityDialogDevice.serial] || !unlockStrategies.length"
              @change="changeDeviceUnlockStrategy(securityDialogDevice, ($event.target as HTMLSelectElement).value)"
            >
              <option v-for="strategy in unlockStrategies" :key="strategy.id" :value="strategy.id">{{ strategy.name }}</option>
            </select>
            <small>{{ selectedUnlockStrategy?.description || '选择由开发人员提供的设备解锁策略。' }}</small>
          </label>
          <label class="pin-field">
            <span>Android 锁屏 PIN</span>
            <input
              v-model="devicePINInputs[securityDialogDevice.serial]"
              type="password"
              inputmode="numeric"
              autocomplete="new-password"
              maxlength="16"
              placeholder="输入 4–16 位数字 PIN"
              @input="devicePINInputs[securityDialogDevice.serial] = (devicePINInputs[securityDialogDevice.serial] || '').replace(/\D/g, '').slice(0, 16)"
            >
          </label>
          <div class="device-security-actions">
            <button
              type="button"
              :disabled="securityLoading[securityDialogDevice.serial] || !/^\d{4,16}$/.test(devicePINInputs[securityDialogDevice.serial] || '')"
              @click="saveDevicePIN(securityDialogDevice)"
            >{{ securityLoading[securityDialogDevice.serial] ? '处理中…' : (deviceSecurity[securityDialogDevice.serial]?.pinConfigured ? '更新 PIN' : '保存 PIN') }}</button>
            <button
              v-if="deviceSecurity[securityDialogDevice.serial]?.pinConfigured"
              class="danger-outline"
              type="button"
              :disabled="securityLoading[securityDialogDevice.serial]"
              @click="removeDevicePIN(securityDialogDevice)"
            >清除 PIN</button>
          </div>
          <label class="auto-unlock-option">
            <input
              type="checkbox"
              :checked="deviceSecurity[securityDialogDevice.serial]?.autoUnlock || false"
              :disabled="!deviceSecurity[securityDialogDevice.serial]?.pinConfigured || securityLoading[securityDialogDevice.serial]"
              @change="changeAutoUnlock(securityDialogDevice, ($event.target as HTMLInputElement).checked)"
            >
            <span>
              <strong>启用自动解锁</strong>
              <small>所有获授权的用户共用此设置。更新 PIN 后需重新启用。</small>
            </span>
          </label>
          <label class="unlock-policy">
            触发模式
            <select :disabled="!dialogSecurity?.pinConfigured || securityLoading[securityDialogDevice.serial]"
              :value="dialogSecurity?.mode || 'connect'"
              @change="changeUnlockPolicy(securityDialogDevice.serial, ($event.target as HTMLSelectElement).value as UnlockMode)">
              <option value="connect">仅连接时解锁</option>
              <option value="continuous">投屏期间持续自动解锁</option>
            </select>
          </label>
          <p v-if="dialogSecurity?.attemptedAt" class="security-note">
            最近输入 · {{ new Date(dialogSecurity.attemptedAt).toLocaleString() }} ·
            {{ dialogSecurity.lastResult === 'unlocked' ? '已解锁' : '结果未确认' }}
          </p>
          <div v-if="dialogSecurity?.block" class="unlock-policy" role="alert">
            <span>{{ dialogSecurity.block === 'boot_changed' ? '手机已重启' : '上次输入结果未确认' }}，自动解锁已暂停</span>
            <button type="button" class="secondary" :disabled="!dialogSecurity.pinConfigured || securityLoading[securityDialogDevice.serial]"
              @click="changeUnlockPolicy(securityDialogDevice.serial, 'resume')">确认恢复</button>
          </div>
          <p v-if="error" role="alert" style="color: #f87171">{{ error }}</p>
          <p v-if="message" role="status">{{ message }}</p>
          <p class="security-note">PIN 仅由管理员设置，查询接口不会返回 PIN 明文。请勿在共享或不可信环境中保存设备锁屏 PIN。</p>
          <footer class="security-dialog-footer">
            <button class="secondary" type="button" @click="closeDeviceSecurity">关闭</button>
          </footer>
        </section>
      </div>
    </Teleport>

    <section class="panel user-management">
      <div class="section-title user-management-heading">
        <div>
          <h2>用户管理</h2>
          <p class="muted">管理普通用户账号及设备访问权限。</p>
        </div>
        <button type="button" @click="showCreateUser = !showCreateUser">
          {{ showCreateUser ? '收起创建表单' : '创建用户' }}
        </button>
      </div>

      <div class="user-stats">
        <div class="stat-card">
          <span class="stat-value">{{ users.length }}</span>
          <span class="stat-label">用户总数</span>
        </div>
        <div class="stat-card">
          <span class="stat-value stat-positive">{{ activeUserCount }}</span>
          <span class="stat-label">正常用户</span>
        </div>
        <div class="stat-card">
          <span class="stat-value">{{ disabledUserCount }}</span>
          <span class="stat-label">已禁用</span>
        </div>
      </div>

      <form v-if="showCreateUser" class="create-user-form" @submit.prevent="addUser">
        <div class="create-form-heading">
          <div>
            <h3>创建普通用户</h3>
            <p class="muted">管理员创建的账号会直接激活，不发送邮箱验证码。</p>
          </div>
        </div>
        <div class="create-fields">
          <label>
            <span>邮箱 <i>必填</i></span>
            <input v-model.trim="email" type="email" autocomplete="email" placeholder="user@example.com" required>
          </label>
          <label>
            <span>用户名 <small>选填</small></span>
            <input v-model.trim="username" autocomplete="username" placeholder="不填写则使用邮箱登录" minlength="2">
          </label>
          <label>
            <span>初始密码 <i>必填</i></span>
            <input v-model="password" type="password" autocomplete="new-password" placeholder="至少 8 位" minlength="8" required>
          </label>
        </div>
        <div class="create-form-actions">
          <button class="secondary" type="button" :disabled="loading" @click="showCreateUser = false">取消</button>
          <button type="submit" :disabled="loading || !email.trim() || password.length < 8">
            {{ loading ? '创建中…' : '确认创建用户' }}
          </button>
        </div>
      </form>

      <div class="user-list-toolbar">
        <div>
          <h3>普通用户列表</h3>
          <p class="muted">共 {{ users.length }} 个用户</p>
        </div>
        <label class="user-search">
          <span class="sr-only">搜索用户</span>
          <input v-model="searchQuery" type="search" placeholder="搜索用户名、邮箱或用户 ID">
        </label>
      </div>

      <div v-if="!users.length" class="empty-state">
        <strong>还没有普通用户</strong>
        <span>点击「创建用户」添加第一个普通用户账号。</span>
      </div>
      <div v-else-if="!filteredUsers.length" class="empty-state">
        <strong>没有找到匹配的用户</strong>
        <span>请尝试其他用户名、邮箱或用户 ID。</span>
      </div>

      <article v-for="user in filteredUsers" :key="user.id" class="user-card">
        <div class="user-card-main">
          <div class="user-avatar">{{ userInitial(user) }}</div>
          <div class="user-identity">
            <strong>{{ user.username || '未设置用户名' }}</strong>
            <span class="user-email">{{ user.email }}</span>
            <span class="user-id">用户 #{{ user.id }}</span>
          </div>
          <span class="status-pill" :class="user.active ? 'is-online' : 'is-offline'">
            {{ user.active ? '正常' : '已禁用' }}
          </span>
          <button
            class="user-status-button"
            :class="user.active ? 'is-disable' : 'is-enable'"
            type="button"
            :disabled="loading"
            @click="toggleUserActive(user)"
          >
            {{ user.active ? '禁用用户' : '启用用户' }}
          </button>
        </div>

        <div class="user-card-footer">
          <span class="authorization-summary">
            <span class="summary-dot"></span>
            已授权 {{ user.devices.length }} 台设备
          </span>
          <button class="manage-devices-button" type="button" @click="toggleUserDevices(user.id)">
            {{ expandedUsers.includes(user.id) ? '收起设备管理' : '管理设备' }}
            <span class="chevron" :class="{ expanded: expandedUsers.includes(user.id) }">⌄</span>
          </button>
        </div>

        <div v-if="expandedUsers.includes(user.id)" class="authorization-panel">
          <div class="authorization-heading">
            <div>
              <h3>设备授权</h3>
              <p class="muted">勾选允许该用户访问的设备。</p>
            </div>
            <span class="selection-count">{{ selectedDevices(user).length }} / {{ devices.length }} 台已选择</span>
          </div>

          <div v-if="!devices.length" class="empty-device-state">
            暂无可分配设备，请先在上方扫描 Android 设备。
          </div>
          <div v-else class="device-options">
            <label v-for="device in devices" :key="device.serial" class="device-option" :class="{ selected: selectedDevices(user).includes(device.serial) }">
              <input v-model="selected[user.id]" type="checkbox" :value="device.serial">
              <span class="device-option-icon">▣</span>
              <span class="device-option-info">
                <strong>{{ device.model || device.product || 'Android 设备' }}</strong>
                <small>{{ device.identityVerified ? device.serial : '设备身份尚未验证' }}</small>
                <small class="device-option-status" :class="deviceTone(device)">{{ deviceStatus(device) }}</small>
              </span>
              <span class="option-check" aria-hidden="true"></span>
            </label>
          </div>

          <div v-if="user.devices.length" class="quality-limit-list">
            <div class="quality-limit-heading"><strong>设备画质权限</strong><small>分别限制该用户在每台设备上可加入的视频流最高画质。</small></div>
            <div v-for="deviceId in user.devices" :key="deviceId" class="quality-limit-row">
              <span>{{ devices.find(item => item.serial === deviceId)?.model || deviceId }}</span>
              <select
                :value="maxQuality[`${user.id}:${deviceId}`] || '1080p'"
                @change="maxQuality[`${user.id}:${deviceId}`] = ($event.target as HTMLSelectElement).value"
              >
                <option v-for="option in VIDEO_QUALITY_OPTIONS.filter(item => item.value)" :key="option.value" :value="option.value">{{ option.label }}</option>
              </select>
              <button type="button" class="secondary" :disabled="qualitySaving[`${user.id}:${deviceId}`]" @click="saveMaxQuality(user, deviceId)">{{ qualitySaving[`${user.id}:${deviceId}`] ? '保存中…' : '保存上限' }}</button>
            </div>
          </div>

          <div class="save-row">
            <span class="muted">
              {{ hasDeviceChanges(user) ? '授权有未保存的变更。' : '默认设备由用户本人主动设置；修改授权不会自动更改默认设备。' }}
            </span>
            <button type="button" @click="saveDevices(user)" :disabled="loading || !hasDeviceChanges(user)">
              {{ loading ? '保存中…' : hasDeviceChanges(user) ? '保存授权' : '已保存' }}
            </button>
          </div>
        </div>
      </article>
    </section>

    <p v-if="error" class="feedback error" role="alert">{{ error }}</p>
    <p v-if="message" class="feedback success" role="status">{{ message }}</p>
    <AdbKeyManager v-if="showAdbKeys" @close="showAdbKeys = false" @changed="updateAdbKeys" @applied="adbKeysApplied" />
    <NetworkDiscoverySettings v-if="showNetworkSettings" @close="showNetworkSettings = false" @saved="networkSettingsSaved" />
    <AdminSettings v-if="showSettings" @close="showSettings = false" @saved="refreshSettings().catch(cause => { error = String(cause) })" />
  </main>
</template>

<style scoped>
.admin-page{min-height:100dvh;background:#0b0d12;color:#f4f6fb;padding:clamp(20px,5vw,56px);font-family:system-ui,sans-serif}
.page-header,.section-title,.user-card-main,.user-card-footer,.save-row,.header-actions{display:flex;justify-content:space-between;align-items:center;gap:12px}
.page-header{max-width:1000px;margin:0 auto 28px;align-items:flex-start}
.eyebrow{font-size:11px;letter-spacing:.16em;color:#8b9bb4}
h1{font-size:30px;margin:8px 0}
h2{font-size:17px;margin:0}
h3{font-size:14px;margin:0}
.muted{color:#9aa5b5;font-size:12px;line-height:1.5}
.panel{max-width:1000px;margin:14px auto;padding:22px;background:#171b24;border:1px solid #2a3240;border-radius:14px}
button{padding:10px 14px;border:0;border-radius:8px;background:#2563eb;color:white;font-weight:600;cursor:pointer;transition:background .15s ease,opacity .15s ease}
button:hover:not(:disabled){background:#1d4ed8}
.secondary{background:#303949;color:#e5eaf2}
.secondary:hover:not(:disabled){background:#3c485c}
button:disabled{opacity:.45;cursor:not-allowed}
.admin-page input:not([type=checkbox]){box-sizing:border-box;width:100%;padding:11px;border:1px solid #3b4658;border-radius:8px;background:#0f131b;color:#fff;outline:none}
.admin-page input:focus{border-color:#5289f5;box-shadow:0 0 0 3px #2563eb26}
.device-section-header{display:grid;grid-template-columns:auto minmax(0,1fr) auto;align-items:stretch;gap:12px;margin-bottom:14px}
.device-section-title{display:flex;align-items:center;white-space:nowrap}
.device-section-info{display:flex;flex-direction:column;justify-content:center;gap:6px;min-width:0}
.device-section-row{display:flex;align-items:center;flex-wrap:wrap;gap:6px 8px;font-size:12px;min-width:0}
.device-summary-text{color:#9aa5b5;overflow-wrap:anywhere}
.compact-config-button{padding:5px 9px;font-size:12px;line-height:1.4;white-space:nowrap}
.device-scan-button{min-width:64px;white-space:nowrap;display:grid;place-items:center}
@media(max-width:600px){.device-section-header{grid-template-columns:minmax(0,1fr) auto;gap:8px}.device-section-title{grid-column:1;grid-row:1}.device-section-info{grid-column:1;grid-row:2}.device-scan-button{grid-column:2;grid-row:1 / 3}}
.status-pill{flex:none;padding:4px 10px;border-radius:999px;font-size:12px;font-weight:600}
.is-online{background:#123b2b;color:#6ee7a8}
.is-offline{background:#3a2830;color:#fda4af}
.is-warning{background:#49391d;color:#fbbf24}
.tone-online{color:#6ee7a8}
.tone-warning{color:#fbbf24}
.tone-muted{color:#8d99aa}
.empty-state{display:grid;gap:6px;justify-items:center;padding:28px 16px;margin-top:16px;border:1px dashed #354154;border-radius:10px;color:#9aa5b5;text-align:center;font-size:12px}
.empty-state strong{color:#e5eaf2;font-size:14px}
.user-management-heading{align-items:flex-start}
.user-stats{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:10px;margin:18px 0 22px}
.stat-card{display:grid;gap:4px;padding:13px 15px;background:#10151e;border:1px solid #293445;border-radius:10px}
.stat-value{font-size:23px;font-weight:700;line-height:1.2;font-variant-numeric:tabular-nums}
.stat-positive{color:#6ee7a8}
.stat-label{font-size:11px;color:#9aa5b5}
.create-user-form{padding:17px;margin:16px 0 22px;background:#10151e;border:1px solid #34445d;border-radius:11px}
.create-form-heading{margin-bottom:14px}
.create-form-heading .muted{margin:5px 0 0}
.create-fields{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:12px}
.create-fields label{display:grid;gap:7px;min-width:0;font-size:12px;color:#dce3ee}
.create-fields label span{display:flex;gap:6px;align-items:center}
.create-fields label i{font-style:normal;color:#fda4af;font-size:10px}
.create-fields label small{color:#9aa5b5;font-size:10px}
.create-form-actions{display:flex;justify-content:flex-end;gap:8px;margin-top:15px}
.user-list-toolbar{display:flex;justify-content:space-between;align-items:center;gap:14px;margin:22px 0 12px;padding-top:17px;border-top:1px solid #2a3240}
.user-list-toolbar .muted{margin:4px 0 0}
.user-search{width:min(320px,48%)}
.user-search input{font-size:12px}
.user-card{padding:15px 16px;margin-top:10px;background:#10151e;border:1px solid #2d394b;border-radius:11px}
.user-card-main{justify-content:flex-start;min-width:0}
.user-avatar{display:grid;place-items:center;flex:none;width:40px;height:40px;border-radius:12px;background:#233956;color:#a9ccff;font-size:16px;font-weight:700}
.user-identity{display:grid;gap:3px;flex:1;min-width:0}
.user-identity strong{font-size:14px;overflow-wrap:anywhere}
.user-email,.user-id{font-size:11px;color:#9aa5b5;overflow-wrap:anywhere}
.user-card-footer{margin-top:13px;padding-top:12px;border-top:1px solid #283140}
.authorization-summary{display:flex;align-items:center;gap:7px;color:#aeb9c9;font-size:12px}
.summary-dot{width:7px;height:7px;border-radius:50%;background:#60a5fa}
.user-status-button{padding:7px 11px;border:1px solid transparent;border-radius:8px;font-size:12px;font-weight:600;cursor:pointer;white-space:nowrap}.user-status-button.is-disable{background:#3b2025;color:#fda4af;border-color:#71313b}.user-status-button.is-enable{background:#173629;color:#86efac;border-color:#286044}.user-status-button:disabled{opacity:.55;cursor:not-allowed}
.manage-devices-button{padding:7px 10px;background:transparent;color:#93c5fd;font-size:12px}
.manage-devices-button:hover:not(:disabled){background:#1c2b40}
.chevron{display:inline-block;margin-left:5px;transition:transform .15s ease}
.chevron.expanded{transform:rotate(180deg)}
.authorization-panel{margin-top:14px;padding:15px;background:#0c1119;border:1px solid #273344;border-radius:10px}
.authorization-heading{display:flex;justify-content:space-between;align-items:flex-start;gap:12px;margin-bottom:12px}
.authorization-heading .muted{margin:4px 0 0}
.selection-count{flex:none;color:#a9c9ff;font-size:11px}
.empty-device-state{padding:16px;border:1px dashed #354154;border-radius:8px;color:#9aa5b5;font-size:12px;text-align:center}
.device-options{display:grid;grid-template-columns:repeat(auto-fit,minmax(220px,1fr));gap:9px}
.device-option{position:relative;display:flex;align-items:flex-start;gap:10px;min-width:0;padding:11px;background:#141b26;border:1px solid #2e3b4e;border-radius:9px;cursor:pointer;transition:border-color .15s ease,background .15s ease}
.device-option.selected{background:#15243a;border-color:#3975c9}
.device-option input{flex:none;margin:3px 0 0;accent-color:#3b82f6}
.device-option-icon{display:grid;place-items:center;flex:none;width:28px;height:28px;border-radius:7px;background:#263548;color:#a9c9ff;font-size:15px}
.device-option-info{display:grid;gap:4px;min-width:0;flex:1}
.device-option-info strong{font-size:12px;color:#e5eaf2}
.device-option-info small{font-size:10px;color:#8d99aa;overflow-wrap:anywhere}
.device-option-info .device-option-status{font-weight:600}
.save-row{margin-top:14px;padding-top:12px;border-top:1px solid #263140}
.save-row .muted{max-width:70%}
.quality-limit-list{display:grid;gap:9px;margin-top:14px;padding:13px;background:#111925;border:1px solid #2d3b50;border-radius:9px}
.quality-limit-heading{display:grid;gap:4px}.quality-limit-heading strong{font-size:12px}.quality-limit-heading small{font-size:11px;color:#9aa5b5}
.quality-limit-row{display:flex;align-items:center;gap:9px}.quality-limit-row span{flex:1;min-width:0;font-size:12px;color:#dce3ee;overflow-wrap:anywhere}
.quality-limit-row select{max-width:180px;padding:9px;border:1px solid #3b4658;border-radius:8px;background:#0f131b;color:#fff}.quality-limit-row button{white-space:nowrap}
.feedback{max-width:1000px;margin:12px auto;padding:11px 13px;border-radius:8px;font-size:12px}
.error{color:#fda4af;background:#3a2029;border:1px solid #63313d}
.success{color:#86efac;background:#153426;border:1px solid #24583d}
.sr-only{position:absolute;width:1px;height:1px;padding:0;margin:-1px;overflow:hidden;clip:rect(0,0,0,0);white-space:nowrap;border:0}
@media(max-width:720px){.create-fields{grid-template-columns:1fr}.user-list-toolbar{align-items:stretch;flex-direction:column}.user-search{width:100%}}
@media(max-width:600px){.quality-limit-row{align-items:stretch;flex-direction:column}.quality-limit-row select{max-width:none}.admin-page{padding:16px}.page-header{flex-direction:column}.header-actions{width:100%}.header-actions button{flex:1}.panel{padding:16px}.user-stats{gap:7px}.stat-card{padding:10px}.stat-value{font-size:20px}.user-card{padding:13px}.user-card-footer{align-items:flex-start}.authorization-heading{flex-direction:column}.selection-count{white-space:normal}.device-options{grid-template-columns:1fr}.save-row{align-items:flex-start;flex-direction:column}.save-row .muted{max-width:none}.save-row button{width:100%}}

.device-security{margin-top:14px;border-top:1px solid #283140;padding-top:13px}
.device-security-summary{display:flex;align-items:center;justify-content:space-between;gap:12px}
.device-security-summary>div{display:grid;gap:4px}
.device-security-summary strong{font-size:13px}
.device-security-summary .muted{font-size:11px}
.device-security-panel{display:grid;gap:12px;margin-top:13px;padding:14px;background:#0c1119;border:1px solid #303b4d;border-radius:9px}
.pin-field{display:grid;gap:7px;color:#dce3ee;font-size:12px}
.pin-field input{max-width:360px;font-variant-numeric:tabular-nums;letter-spacing:.18em}
.device-security-actions{display:flex;gap:8px;flex-wrap:wrap}
.danger-outline{background:#3b2025;color:#fda4af;border:1px solid #71313b}
.danger-outline:hover:not(:disabled){background:#512a32}
.auto-unlock-option{display:flex;align-items:flex-start;gap:9px;padding-top:11px;border-top:1px solid #283140;cursor:pointer}
.auto-unlock-option input{width:16px;height:16px;margin:2px 0 0;accent-color:#2563eb}
.auto-unlock-option span{display:grid;gap:4px}
.auto-unlock-option strong{font-size:12px;color:#e5eaf2}
.auto-unlock-option small,.security-note{font-size:11px;line-height:1.5;color:#8f9bad}
.security-note{margin:0}
.device-security-unavailable{margin-top:12px;padding-top:11px;border-top:1px solid #283140;color:#8f9bad;font-size:11px}

.device-strategy-field{display:grid;gap:7px}
.device-strategy-field select{width:100%;min-height:42px;padding:10px 12px;border:1px solid #3b4658;border-radius:9px;background:#151a23;color:inherit;font:inherit}
.device-strategy-field small{color:#9aa5b5;font-size:12px;line-height:1.5}

.primary-action{background:#2563eb}
.enable-tcp-button{margin-top:8px}
.device-security{margin-top:14px;border-top:1px solid #283140;padding-top:13px}
.device-security-summary{display:flex;align-items:flex-start;gap:18px;flex-wrap:wrap}
.device-security-summary>strong{font-size:13px;white-space:nowrap}
.device-security-status{display:flex;gap:10px 20px;flex-wrap:wrap;color:#9aa5b5;font-size:12px}
.device-security-status b{color:#dce3ee;font-weight:600}
.security-dialog-backdrop{position:fixed;inset:0;z-index:1000;display:grid;place-items:center;padding:20px;background:#000a;backdrop-filter:blur(5px)}
.security-dialog{width:min(100%,520px);max-height:min(90dvh,760px);overflow:auto;padding:22px;background:#171d28;border:1px solid #39465a;border-radius:16px;box-shadow:0 24px 80px #0009;display:grid;gap:16px}
.security-dialog-header{display:flex;align-items:flex-start;justify-content:space-between;gap:12px}
.security-dialog-header h2{margin:0 0 5px;font-size:18px}
.security-dialog-header p{margin:0;overflow-wrap:anywhere}
.dialog-close{width:34px;height:34px;padding:0;background:#303949;color:#dce3ee;font-size:23px;line-height:1}
.security-dialog-footer{display:flex;justify-content:flex-end;padding-top:4px;border-top:1px solid #303949}
@media(max-width:600px){
 .device-security-summary{display:grid;gap:9px}
 .security-dialog{padding:17px}
}

.ignored-section{margin-top:18px;border-top:1px solid #303949;padding-top:14px}
.ignored-toggle{display:flex;justify-content:space-between;align-items:center;gap:12px;width:100%;text-align:left}
</style>
<style scoped>
.security-value {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 58px;
  padding: 3px 9px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
  text-align: center;
  white-space: nowrap;
}
.security-enabled { background: #123b2b; color: #6ee7a8; }
.security-disabled { background: #303949; color: #aab4c3; }
</style>


<style scoped>
.unlock-policy { display:flex; flex-wrap:wrap; gap:8px; align-items:center; justify-content:space-between; margin:12px 0; font-size:14px; }
.unlock-policy select { max-width:100%; padding:7px; border-radius:7px; }
.security-dialog { max-height:85dvh; overflow-y:auto; }
</style>
