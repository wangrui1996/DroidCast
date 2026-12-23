#!/usr/bin/env node
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import path from 'node:path';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const args = process.argv.slice(2);
const options = {
  runtimeMode: process.env.RUNTIME_MODE || 'production',
  port: Number(process.env.VITE_PORT || 5173),
  apiTarget: process.env.API_TARGET || 'http://127.0.0.1:8080',
  host: process.env.VITE_HOST || '0.0.0.0',
};
const viteArgs = [];

function takeValue(index, flag) {
  const value = args[index + 1];
  if (!value || value.startsWith('--')) throw new Error(`${flag} requires a value`);
  return value;
}

for (let i = 0; i < args.length; i += 1) {
  const arg = args[i];
  if (arg === '--runtime-mode') {
    options.runtimeMode = takeValue(i, arg); i += 1;
  } else if (arg.startsWith('--runtime-mode=')) {
    options.runtimeMode = arg.split('=', 2)[1];
  } else if (arg === '--port') {
    options.port = Number(takeValue(i, arg)); i += 1;
  } else if (arg.startsWith('--port=')) {
    options.port = Number(arg.split('=', 2)[1]);
  } else if (arg === '--api-target') {
    options.apiTarget = takeValue(i, arg); i += 1;
  } else if (arg.startsWith('--api-target=')) {
    options.apiTarget = arg.split('=', 2)[1];
  } else if (arg === '--host') {
    options.host = takeValue(i, arg); i += 1;
  } else if (arg.startsWith('--host=')) {
    options.host = arg.split('=', 2)[1];
  } else {
    viteArgs.push(arg);
  }
}

if (!['production', 'codeserver'].includes(options.runtimeMode)) {
  throw new Error(`Unsupported runtime mode "${options.runtimeMode}". Use production or codeserver.`);
}
if (!Number.isInteger(options.port) || options.port < 1 || options.port > 65535) {
  throw new Error(`Invalid Vite port: ${options.port}`);
}

const basePath = options.runtimeMode === 'codeserver'
  ? `/absproxy/${options.port}/`
  : '/';

const env = {
  ...process.env,
  RUNTIME_MODE: options.runtimeMode,
  VITE_PORT: String(options.port),
  API_TARGET: options.apiTarget,
  BASE_PATH: basePath,
};

console.log(`[web] runtime mode: ${options.runtimeMode}`);
console.log(`[web] listen: ${options.host}:${options.port}`);
console.log(`[web] Vite base: ${basePath}`);
if (options.runtimeMode === 'codeserver') {
  console.log(`[web] code-server URL path: /proxy/${options.port}${basePath}`);
}
console.log(`[web] API target: ${options.apiTarget}`);

const viteBin = process.platform === 'win32' ? 'vite.cmd' : 'vite';
const child = spawn(viteBin, ['--host', options.host, '--port', String(options.port), '--strictPort', ...viteArgs], {
  cwd: root,
  env,
  stdio: 'inherit',
  shell: process.platform === 'win32',
});

child.on('error', error => {
  console.error(`[web] failed to start Vite: ${error.message}`);
  process.exitCode = 1;
});
child.on('exit', (code, signal) => {
  if (signal) process.kill(process.pid, signal);
  else process.exitCode = code ?? 1;
});

for (const signal of ['SIGINT', 'SIGTERM']) {
  process.on(signal, () => child.kill(signal));
}
