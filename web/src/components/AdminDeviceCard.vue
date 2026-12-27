<script setup lang="ts">
import type { AdminDevice, DeviceSecurityStatus, UnlockStrategy } from '../api/devices';
import { deviceStatus, deviceTone, usbStatus, tcpStatus, connectionTone } from '../utils/deviceDisplay';
defineProps<{ device: AdminDevice; security?: DeviceSecurityStatus; unlockStrategies: UnlockStrategy[]; loading: boolean; tcpConfigured: boolean }>();
const emit = defineEmits<{ security: [device: AdminDevice]; select: [serial: string]; 'enable-tcp': [device: AdminDevice]; 'toggle-ignore': [device: AdminDevice] }>();
</script>
<template>
      <article class="device-card">
        <div class="device-card-header">
          <span class="status-pill device-status" :class="deviceTone(device)">{{ deviceStatus(device) }}</span>
          <div class="device-heading">
            <strong>{{ device.model || device.product || 'Android 设备' }}</strong>
            <span class="device-id">设备 ID：{{ device.identityVerified ? device.serial : '尚未验证' }}</span>
          </div>
          <div class="device-card-actions">
            <button class="secondary" type="button" :disabled="loading" @click="emit('toggle-ignore', device)">{{ device.ignored ? '取消忽略' : '忽略' }}</button>
            <button
              v-if="device.identityVerified"
              :disabled="loading"
              class="secondary"
              type="button"
              @click="emit('security', device)"
            >设置 PIN</button>
            <button class="primary-action" type="button" :disabled="device.state !== 'device'" @click="emit('select', device.serial)">
              进入设备
            </button>
          </div>
        </div>

        <div class="connection-section">
          <h3>连接状态</h3>
          <div class="connection-row">
            <span class="connection-name"><span class="connection-icon">USB</span>USB</span>
            <span class="connection-value" :class="connectionTone(usbStatus(device))">{{ usbStatus(device) }}</span>
          </div>
          <div class="connection-row tcp-connection-row">
            <span class="connection-name"><span class="connection-icon tcp">TCP</span>TCP ADB</span>
            <span v-if="device.tcpSerial" class="connection-address" :title="device.tcpSerial">{{ device.tcpSerial }}</span>
            <span class="connection-value" :class="connectionTone(tcpStatus(device))">{{ tcpStatus(device) }}</span>
          </div>
          <button
            v-if="device.usbSerial && !device.tcpSerial && device.connectionType === 'usb' && ['device', 'identity_unverified'].includes(device.state)"
            class="secondary enable-tcp-button"
            type="button"
            :disabled="loading || !tcpConfigured"
            @click="emit('enable-tcp', device)"
          >启用 TCP ADB</button>
        </div>

        <div class="connection-section device-security">
          <h3>设备安全</h3>
          <template v-if="device.identityVerified">
            <div class="connection-row">
              <span class="connection-name">锁屏 PIN</span>
              <span class="security-value" :class="security?.pinConfigured ? 'security-enabled' : 'security-disabled'">
                {{ security?.pinConfigured ? '已设置' : '未设置' }}
              </span>
            </div>
            <div class="connection-row">
              <span class="connection-name">一键解锁</span>
              <span class="security-value" :class="security?.autoUnlock ? 'security-enabled' : 'security-disabled'">
                {{ security?.autoUnlock ? '已启用' : '已关闭' }}
              </span>
            </div>
            <div class="connection-row">
              <span class="connection-name">解锁策略</span>
              <span class="connection-value">
                {{ unlockStrategies.find(item => item.id === (security?.strategyId || 'auto'))?.name || '通用策略' }}
              </span>
            </div>
          </template>
          <div v-else class="connection-row">
            <span class="connection-name">锁屏 PIN / 一键解锁</span>
            <span class="connection-value tone-muted">设备身份尚未验证</span>
          </div>
        </div>
      </article>
</template>
<style scoped>
.device-card{padding:17px 18px;margin-top:14px;background:#10151e;border:1px solid #303949;border-radius:12px}
.device-card-header{display:flex;align-items:flex-start;justify-content:space-between;gap:16px}
.device-heading{display:flex;flex-direction:column;gap:5px;min-width:0}
.device-heading strong{font-size:16px}
.device-id{font-size:12px;color:#9aa5b5;overflow-wrap:anywhere}
.connection-section{margin-top:16px;padding-top:13px;border-top:1px solid #283140}
.connection-section h3{font-size:12px;font-weight:600;color:#9aa5b5;margin:0 0 9px}
.connection-row{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:7px 0;font-size:13px}
.connection-name{display:flex;align-items:center;gap:9px;color:#dce3ee}
.connection-icon{display:inline-flex;align-items:center;justify-content:center;width:30px;height:22px;border-radius:5px;background:#273342;color:#cbd5e1;font-size:10px;font-weight:700}
.connection-icon.tcp{background:#17334a;color:#7dd3fc}
.connection-value{font-size:12px;text-align:right}
.tone-online{color:#6ee7a8}
.tone-warning{color:#fbbf24}
.tone-muted{color:#8d99aa}
.tcp-connection-row{gap:8px}.tcp-connection-row .connection-name,.tcp-connection-row .connection-value{flex:none;white-space:nowrap}.tcp-connection-row .connection-icon{flex:none}.connection-address{flex:1;min-width:0;color:#8d99aa;font-size:11px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;text-align:left;user-select:all}
.device-card-actions{display:flex;justify-content:flex-end;gap:8px;margin-top:14px}
.device-card-header{display:grid;grid-template-columns:68px minmax(0,1fr) auto;align-items:center;gap:13px}
.device-status{grid-row:1;display:flex;min-height:52px;align-items:center;justify-content:center;text-align:center;white-space:nowrap}
.device-card-actions{display:flex;align-items:center;justify-content:flex-end;gap:8px;margin:0}
.device-card-actions button{white-space:nowrap}
.primary-action{background:#2563eb}
.enable-tcp-button{margin-top:8px}
.device-security{margin-top:14px;border-top:1px solid #283140;padding-top:13px}
button{padding:10px 14px;border:0;border-radius:8px;background:#2563eb;color:white;font-weight:600;cursor:pointer;transition:background .15s ease,opacity .15s ease}
button:hover:not(:disabled){background:#1d4ed8}
.secondary{background:#303949;color:#e5eaf2}
.secondary:hover:not(:disabled){background:#3c485c}
button:disabled{opacity:.45;cursor:not-allowed}
.status-pill{flex:none;padding:4px 10px;border-radius:999px;font-size:12px;font-weight:600}
.is-online{background:#123b2b;color:#6ee7a8}
.is-offline{background:#3a2830;color:#fda4af}
.is-warning{background:#49391d;color:#fbbf24}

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

@media(max-width:600px){.device-card{padding:14px}.device-card-header{grid-template-columns:54px minmax(0,1fr);gap:10px}.device-status{grid-column:1;grid-row:1;min-height:54px;white-space:normal;padding:4px}.device-heading{grid-column:2;grid-row:1}.device-card-actions{grid-column:1/-1;justify-content:flex-end;flex-wrap:wrap}.device-card-actions button{flex:1}}
@media(max-width:360px){.tcp-connection-row .connection-icon{display:none}.tcp-connection-row{gap:6px}}
</style>
