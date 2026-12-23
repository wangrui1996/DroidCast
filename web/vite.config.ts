import { defineConfig, loadEnv } from 'vite';
import vue from '@vitejs/plugin-vue';

function normalizeBase(value: string): string {
  if (!value || value === '/') return '/';
  return `/${value.replace(/^\/+|\/+$/g, '')}/`;
}

export default defineConfig(({ mode }) => {
  const env = { ...loadEnv(mode, process.cwd(), ''), ...process.env };
  const runtimeMode = env.RUNTIME_MODE || 'production';
  const target = env.API_TARGET || 'http://127.0.0.1:8080';
  const port = Number(env.VITE_PORT || 5173);
  const base = normalizeBase(env.BASE_PATH || '/');

  if (!['production', 'codeserver'].includes(runtimeMode)) {
    throw new Error(`Unsupported RUNTIME_MODE: ${runtimeMode}`);
  }

  // Match the public base path before proxying. In code-server mode the
  // browser-visible request is /absproxy/<port>/api|ws, while code-server's
  // outer /proxy/<port>/ forwarding layer is stripped before it reaches Vite.
  // Strip only Vite's base prefix before forwarding to the Go backend.
  const proxyBase = base === '/' ? '' : base.replace(/\/$/, '');
  const stripBase = (requestPath: string) =>
    proxyBase ? requestPath.slice(proxyBase.length) || '/' : requestPath;

  const proxy = {
    [`${proxyBase}/api`]: {
      target,
      changeOrigin: true,
      rewrite: stripBase,
    },
    [`${proxyBase}/ws`]: {
      target,
      changeOrigin: false,
      ws: true,
      rewrite: stripBase,
    },
  };

  return {
    base,
    plugins: [vue()],
    server: {
      host: env.VITE_HOST || '0.0.0.0',
      port,
      strictPort: true,
      proxy,
    },
    build: { outDir: 'dist', emptyOutDir: true },
  };
});
