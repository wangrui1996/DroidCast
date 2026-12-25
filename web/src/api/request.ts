import { apiUrl } from '../config/runtime';

export async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const response = await fetch(apiUrl(path), { ...init, credentials: 'same-origin', cache: 'no-store' });
  if (!response.ok) throw new Error((await response.text()) || `请求失败 (${response.status})`);
  return response.json() as Promise<T>;
}
