import type { RuntimeConfig } from './types';

// Vite replaces BASE_URL using the runtime mode selected by scripts/start.mjs.
// In code-server mode this is /absproxy/<port>/; in production it is /.
// The outer code-server /proxy/<port>/ forwarding prefix is not part of BASE_URL.
function normalizeBase(value: string): string {
  if (!value || value === '/') return '/';
  return `/${value.replace(/^\/+|\/+$/g, '')}/`;
}

const basePath = normalizeBase(import.meta.env.BASE_URL || '/');

export const runtimeConfig: RuntimeConfig = {
  mode: basePath.startsWith('/absproxy/') ? 'codeserver' : 'production',
  basePath,
  apiBase: `${basePath}api/`,
};

function appPath(path: string): string {
  return `${basePath}${path.replace(/^\/+/, '')}`;
}

export function apiUrl(path: string): string {
  return appPath(`api/${path.replace(/^\/+/, '')}`);
}

export function websocketUrl(path = 'ws'): string {
  const scheme = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${scheme}//${window.location.host}${appPath(path)}`;
}

export function httpUrl(path: string): string {
  return new URL(appPath(path), window.location.origin).toString();
}
