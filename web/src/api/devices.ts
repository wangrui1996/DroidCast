import { request } from './request';

export interface AndroidDevice {
  serial: string;
  identityVerified?: boolean;
  state: string;
  model?: string;
  product?: string;
  connectionType?: string;
  activeSerial?: string;
  usbSerial?: string;
  tcpSerial?: string;
  usbState?: string;
  tcpState?: string;
}
export interface AdminDevice extends AndroidDevice { ignored: boolean; }
export interface DevicePreferences { deviceId: string; ignored: boolean; }
export function setDeviceIgnored(deviceId: string, ignored: boolean): Promise<DevicePreferences> {
  return request<DevicePreferences>(`admin/devices/${encodeURIComponent(deviceId)}/preferences`, {
    method: 'PATCH', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ignored }),
  });
}
export const VIDEO_QUALITY_OPTIONS = [
  { value: '', label: '跟随系统推荐' },
  { value: '480p', label: '流畅 · 480p' },
  { value: '720p', label: '均衡 · 720p' },
  { value: '1080p', label: '高清 · 1080p' },
  { value: 'original', label: '原始分辨率' },
] as const;
export interface DeviceVideoQuality { preferredQuality: string; maxQuality: string; }
export interface UserDeviceList {
  devices: AndroidDevice[];
  defaultDeviceId: string;
}
export function listMyDevices(): Promise<UserDeviceList> { return request<UserDeviceList>('devices'); }
export function setDefaultDevice(deviceId: string): Promise<{ defaultDeviceId: string }> {
  return request('me/default-device', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ deviceId }) });
}
export interface AdminUser {
  id: number;
  email: string;
  username: string;
  active: boolean;
  defaultDeviceId?: string;
  devices: string[];
}
export function listAdminDevices(): Promise<AdminDevice[]> { return request<AdminDevice[]>('admin/devices'); }
export function listUsers(): Promise<AdminUser[]> { return request<AdminUser[]>('admin/users'); }
export function createUser(email: string, username: string, password: string): Promise<AdminUser> {
  return request<AdminUser>('admin/users', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ email, username, password }) });
}
export function setUserDevices(userId: number, devices: string[]): Promise<{ success: boolean }> {
  return request(`admin/users/${userId}/devices`, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ devices }) });
}




export interface WirelessConnection {
  usbSerial: string;
  ipAddress: string;
  port: number;
  tcpSerial: string;
}
export function scanAdminDevices(): Promise<AdminDevice[]> {
  return request<AdminDevice[]>('admin/devices/scan', { method: 'POST' });
}
export function enableTCPADB(usbSerial: string, port = 5555): Promise<WirelessConnection> {
  return request<WirelessConnection>('admin/devices/tcp/enable', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ usbSerial, port }),
  });
}

export function setUserActive(userId: number, active: boolean): Promise<{ success: boolean; active: boolean }> {
  return request(`admin/users/${userId}/status`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ active }),
  });
}


export interface DeviceSecurityStatus {
  deviceId: string;
  pinConfigured: boolean;
  autoUnlock: boolean;
  mode?: UnlockMode;
  block?: string;
  attemptedAt?: string;
  lastResult?: string;
  strategyId: string;
  updatedAt?: string;
}

export function getDeviceSecurity(deviceId: string): Promise<DeviceSecurityStatus> {
  return request<DeviceSecurityStatus>(`admin/devices/${encodeURIComponent(deviceId)}/security`);
}

export function setDevicePIN(deviceId: string, pin: string): Promise<{ success: boolean; pinConfigured: boolean }> {
  return request(`admin/devices/${encodeURIComponent(deviceId)}/security/pin`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ pin }),
  });
}

export function clearDevicePIN(deviceId: string): Promise<{ success: boolean; pinConfigured: boolean; autoUnlock: boolean }> {
  return request(`admin/devices/${encodeURIComponent(deviceId)}/security/pin`, { method: 'DELETE' });
}

export function setDeviceAutoUnlock(deviceId: string, enabled: boolean): Promise<{ success: boolean; autoUnlock: boolean }> {
  return request(`admin/devices/${encodeURIComponent(deviceId)}/security/auto-unlock`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ enabled }),
  });
}

export interface UnlockStrategy {
  id: string;
  name: string;
  description: string;
}

export function listUnlockStrategies(): Promise<{ strategies: UnlockStrategy[] }> {
  return request<{ strategies: UnlockStrategy[] }>('admin/unlock-strategies');
}

export function setDeviceUnlockStrategy(deviceId: string, strategyId: string): Promise<{ success: boolean; strategyId: string }> {
  return request(`admin/devices/${encodeURIComponent(deviceId)}/security/strategy`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ strategyId }),
  });
}

export function getMyDeviceVideoQuality(deviceId: string): Promise<DeviceVideoQuality> {
  return request<DeviceVideoQuality>(`me/device-quality?deviceId=${encodeURIComponent(deviceId)}`);
}
export function setMyDeviceVideoQuality(deviceId: string, preferredQuality: string): Promise<{success:boolean;preferredQuality:string}> {
  return request('me/device-quality', { method:'PUT', headers:{'Content-Type':'application/json'}, body:JSON.stringify({deviceId,preferredQuality}) });
}
export function getUserDeviceMaxQuality(userId: number, deviceId: string): Promise<{maxQuality:string}> {
  return request<{maxQuality:string}>(`admin/users/${userId}/devices/${encodeURIComponent(deviceId)}/quality`);
}
export function setUserDeviceMaxQuality(userId: number, deviceId: string, maxQuality: string): Promise<{success:boolean;maxQuality:string}> {
  return request(`admin/users/${userId}/devices/${encodeURIComponent(deviceId)}/quality`, { method:'PUT', headers:{'Content-Type':'application/json'}, body:JSON.stringify({maxQuality}) });
}

export type UnlockMode = 'connect' | 'continuous';

export async function updateUnlockPolicy(id: string, mode: UnlockMode | 'resume'): Promise<DeviceSecurityStatus> {
  const resume = mode === 'resume';
  await request(`admin/devices/${encodeURIComponent(id)}/security/${resume ? 'resume' : 'mode'}`, {
    method: resume ? 'POST' : 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(resume ? { confirm: true } : { mode }),
  });
  return getDeviceSecurity(id);
}
