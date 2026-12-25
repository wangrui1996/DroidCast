import { request } from './request';

export interface AdbKey { fingerprint: string; name: string; createdAt: number; builtin: boolean }
export interface AdbKeyState { keys: AdbKey[]; pendingApply: boolean }
interface ApplyState { pendingApply: boolean }
const path = 'admin/adb/keys';
export const MAX_ADB_KEY_SIZE = 16 * 1024;
export function listAdbKeys(): Promise<AdbKeyState> { return request(path); }
export function importAdbKey(name: string, file: File): Promise<ApplyState & { key: AdbKey }> {
  const body = new FormData();
  body.append('name', name.trim());
  body.append('file', file);
  return request(path, { method: 'POST', body });
}
export function deleteAdbKey(fingerprint: string): Promise<ApplyState> {
  return request(`${path}/${encodeURIComponent(fingerprint)}`, { method: 'DELETE' });
}
export function applyAdbKeys(): Promise<ApplyState> { return request(`${path}/apply`, { method: 'POST' }); }
export function adbKeyError(cause: unknown): string {
  const message = cause instanceof Error ? cause.message : String(cause);
  try {
    const data = JSON.parse(message);
    if (data.code === 'ADB_KEY_ALREADY_EXISTS') return `该密钥已存在：${data.existingName || '已有密钥'}`;
    if (typeof data.error === 'string') return data.error;
  } catch { /* Plain HTTP error. */ }
  return message;
}
