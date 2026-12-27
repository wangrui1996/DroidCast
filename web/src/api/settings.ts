import { apiUrl } from '../config/runtime';

export interface SystemSettings {
  networkScanCIDR: string;
  networkScanPort: number;
  originCheckEnabled: boolean;
  allowedOrigins: string[];
  videoTransport: 'websocket' | 'webrtc';
  defaultVideoQuality: '480p' | '720p' | '1080p' | 'original';
  registrationEnabled: boolean;
  registrationEmailVerification: boolean;
  smtpHost: string;
  smtpTLSServerName: string;
  smtpPort: number;
  smtpUsername: string;
  smtpFrom: string;
  smtpPassword: string;
  smtpPasswordConfigured: boolean;
}

async function request<T>(method: 'GET' | 'PUT', body?: SystemSettings): Promise<T> {
  const response = await fetch(apiUrl('admin/settings'), {
    method,
    credentials: 'same-origin',
    cache: 'no-store',
    headers: body ? { 'Content-Type': 'application/json' } : undefined,
    body: body ? JSON.stringify(body) : undefined,
  });
  if (!response.ok) {
    const message = await response.text();
    throw new Error(response.status === 401
      ? '登录已失效，请重新登录'
      : (message || `请求失败 (${response.status})`));
  }
  return await response.json() as T;
}

export function loadSystemSettings(): Promise<SystemSettings> {
  return request<SystemSettings>('GET');
}

export function saveSystemSettings(value: SystemSettings): Promise<SystemSettings> {
  const { smtpPasswordConfigured: _configured, ...payload } = value;
  return request<SystemSettings>('PUT', payload as SystemSettings);
}
export async function testSMTP(to: string): Promise<void> {
  const response = await fetch(apiUrl('admin/settings/email/test'), { method:'POST', credentials:'same-origin', cache:'no-store', headers:{'Content-Type':'application/json'}, body:JSON.stringify({to}) });
  if (!response.ok) throw new Error((await response.text()) || 'SMTP 测试失败');
}

export type NetworkDiscoverySettings = Pick<SystemSettings, 'networkScanCIDR' | 'networkScanPort'>;

export async function saveNetworkDiscoverySettings(value: NetworkDiscoverySettings): Promise<SystemSettings> {
  const latest = await loadSystemSettings();
  return saveSystemSettings({ ...latest, ...value, smtpPassword: '' });
}
