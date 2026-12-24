<script setup lang="ts">
import { onMounted, onBeforeUnmount, nextTick, ref } from 'vue';
import AssistiveTouch from './components/AssistiveTouch.vue';
import Login from './components/Login.vue';
import AdminDashboard from './components/AdminDashboard.vue';
import DeviceSelector from './components/DeviceSelector.vue';
import type { AuthSession } from './api/auth';
import { getSession, logout } from './api/auth';
import { createTransport } from './transport/factory';
import type { ControlEvent, TransportClient, TransportKind } from './transport/types';
import { apiUrl } from './config/runtime';
import { H264CanvasDecoder } from './video/decoder';

interface AndroidDevice {
  serial: string;
  state: string;
  model?: string;
  connectionType?: string;
}

interface DeviceSnapshot {
  status: string;
  connected: boolean;
  serial?: string;
  deviceId?: string;
  scrcpyRunning: boolean;
  audioAvailable?: boolean;
  activeQuality?: string;
  error?: string;
  devices: AndroidDevice[];
}

interface ServiceConfig {
  transport: TransportKind;
  deviceEnabled: boolean;
}

const canvas = ref<HTMLCanvasElement>();
const remoteVideo = ref<HTMLVideoElement>();
const backdropVideo = ref<HTMLVideoElement>();
const backdropCanvas = ref<HTMLCanvasElement>();
const remoteAudio = ref<HTMLAudioElement>();
const audioEnabled = ref(false);
const audioAvailable = ref(false);
const status = ref('正在初始化');
const authResolved = ref(false);
const authenticated = ref(false);
const role = ref('');
const username = ref('');
const page = ref<'login' | 'admin' | 'devices' | 'remote'>('login');
const defaultDeviceId = ref('');
const selectedDeviceSerial = ref('');
const transportName = ref<TransportKind>('websocket');
const showKeyboard = ref(false);
const keyboardText = ref('');

let client: TransportClient | undefined;
let decoder: H264CanvasDecoder | undefined;
let devicePollTimer: number | undefined;
let disposed = false;
let deviceConnectPromise: Promise<void> | undefined;
let lastConnectAttempt = 0;
const activePointers = new Set<number>();
const DEVICE_POLL_INTERVAL_MS = 3_000;
const CONNECT_RETRY_INTERVAL_MS = 5_000;

async function fetchDeviceSnapshot(): Promise<DeviceSnapshot> {
  const response = await fetch(apiUrl('device'), { cache: 'no-store', credentials: 'same-origin' });
  if (!response.ok) throw new Error(`读取 Android 设备状态失败 (${response.status})`);
  return await response.json() as DeviceSnapshot;
}

async function connectDevice(serial: string): Promise<void> {
  if (deviceConnectPromise) return deviceConnectPromise;

  const operation = connectDeviceOnce(serial);
  deviceConnectPromise = operation;
  try {
    await operation;
  } finally {
    if (deviceConnectPromise === operation) deviceConnectPromise = undefined;
  }
}

async function connectDeviceOnce(serial: string): Promise<void> {
  const snapshot = await fetchDeviceSnapshot();

  // Always ask the backend to join/validate this device session. It chooses
  // the user's saved profile, enforces the admin ceiling and shares any
  // existing stream before the browser subscribes to video.
  const target = snapshot.devices.find(device => device.serial === serial);
  if (!target || target.state !== 'device') {
    const unauthorized = target?.state === 'unauthorized';
    status.value = unauthorized
      ? '手机尚未授权，请在 Android 设备上允许 USB 调试'
      : '等待 Android 设备连接';
    if (snapshot.error) console.warn('[device]', snapshot.error);
    return;
  }

  if (snapshot.connected && snapshot.deviceId && snapshot.deviceId !== serial) {
    const disconnected = await fetch(apiUrl('device/disconnect'), { method: 'POST', credentials: 'same-origin' });
    if (!disconnected.ok) throw new Error('切换设备失败：无法断开当前设备');
  }

  status.value = '正在启动 Android 投屏服务';
  lastConnectAttempt = Date.now();

  const response = await fetch(apiUrl('device/connect'), {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ serial }),
  });

  const result = await response.json().catch(() => ({})) as DeviceSnapshot & { error?: string };
  if (!response.ok) {
    throw new Error(result.error || `连接 Android 设备失败 (${response.status})`);
  }
  audioAvailable.value = result.audioAvailable === true;
  if (result.status !== 'ready' || !result.scrcpyRunning) {
    throw new Error(result.error || 'Scrcpy 会话尚未就绪');
  }

  status.value = result.activeQuality ? `手机已连接 · ${result.activeQuality} · 等待视频画面` : '手机已连接，等待视频画面';
}

async function pollDevice(serial: string): Promise<void> {
  if (disposed || deviceConnectPromise) return;

  try {
    const snapshot = await fetchDeviceSnapshot();
    audioAvailable.value = snapshot.audioAvailable === true;
    if (!audioAvailable.value && audioEnabled.value) {
      audioEnabled.value = false;
      client?.setAudioEnabled(false);
    }
    if (snapshot.status === 'ready' && snapshot.scrcpyRunning && snapshot.deviceId === serial) return;

    const target = snapshot.devices.find(device => device.serial === serial);
    if (!target || target.state !== 'device') {
      const unauthorized = target?.state === 'unauthorized';
      status.value = unauthorized
        ? '手机尚未授权，请在 Android 设备上允许 USB 调试'
        : '等待 Android 设备连接';
      return;
    }

    if (Date.now() - lastConnectAttempt < CONNECT_RETRY_INTERVAL_MS) return;
    await connectDevice(serial);
  } catch (error) {
    status.value = error instanceof Error ? error.message : 'Android 设备连接失败';
  }
}

async function start(serial: string): Promise<void> {
  try {
    const response = await fetch(apiUrl('config'), { cache: 'no-store', credentials: 'same-origin' });
    if (!response.ok) throw new Error(`读取服务配置失败 (${response.status})`);
    const config = await response.json() as ServiceConfig;
    transportName.value = config.transport;

    client = createTransport(config.transport);
    client.onStatus?.(message => {
      if (!disposed) status.value = message;
    });

    if (config.transport === 'websocket') {
      if (!canvas.value) throw new Error('Canvas 尚未初始化');
      decoder = new H264CanvasDecoder(canvas.value, message => {
        if (!disposed) status.value = message;
      }, backdropCanvas.value);
      client.onVideoPacket(packet => decoder?.push(packet));
    }

    if (config.deviceEnabled) {
      devicePollTimer = window.setInterval(() => void pollDevice(serial), DEVICE_POLL_INTERVAL_MS);
      try {
        await connectDevice(serial);
      } catch (error) {
        status.value = error instanceof Error ? error.message : 'Android 设备连接失败';
        return;
      }
    }

    // The backend has selected/validated the Scrcpy profile first. Both
    // transports replay cached SPS/PPS + IDR, so subscribing afterwards does
    // not lose the first video frame and prevents unauthorized quality access.
    try {
      await client.connect();
    } catch (error) {
      status.value = error instanceof Error ? error.message : '视频通道连接失败';
      // WebSocketClient continues reconnecting in the background.
    }

    if (!config.deviceEnabled) {
      status.value = '视频通道已连接 · 设备服务未启用';
    }
  } catch (error) {
    status.value = error instanceof Error ? error.message : '初始化失败';
  }
}

function control(event: unknown): void {
  const controlEvent = event as ControlEvent;
  if (controlEvent.type === 'system' && controlEvent.action === 'keyboard') {
    showKeyboard.value = !showKeyboard.value;
    return;
  }
  if (controlEvent.type === 'system' && controlEvent.action === 'fullscreen') {
    if (!document.fullscreenElement) void document.documentElement.requestFullscreen?.();
    else void document.exitFullscreen?.();
    return;
  }
  client?.sendControl(controlEvent);
}

function sendText(): void {
  const text = keyboardText.value;
  if (!text) return;
  client?.sendControl({ type: 'text', text });
  keyboardText.value = '';
  showKeyboard.value = false;
}

function displayedSize(): { width: number; height: number } | undefined {
  if (transportName.value === 'webrtc' && remoteVideo.value?.videoWidth) {
    return { width: remoteVideo.value.videoWidth, height: remoteVideo.value.videoHeight };
  }
  if (canvas.value?.width && canvas.value.height) {
    return { width: canvas.value.width, height: canvas.value.height };
  }
  return undefined;
}

function pointer(event: PointerEvent, action: string): void {
  const element = canvas.value;
  if (!element) return;

  if (action === 'down' && !element.hasPointerCapture(event.pointerId)) {
    element.setPointerCapture(event.pointerId);
  }
  if (action !== 'down' && !activePointers.has(event.pointerId)) return;

  const rect = element.getBoundingClientRect();
  const source = displayedSize();
  let left = rect.left;
  let top = rect.top;
  let width = rect.width;
  let height = rect.height;

  // The phone image is letterboxed with object-fit: contain. Map touch points
  // to the actual image rectangle rather than the surrounding black bars.
  if (source && source.width > 0 && source.height > 0) {
    const scale = Math.min(rect.width / source.width, rect.height / source.height);
    width = source.width * scale;
    height = source.height * scale;
    left += (rect.width - width) / 2;
    top += (rect.height - height) / 2;
  }

  const rawX = (event.clientX - left) / width;
  const rawY = (event.clientY - top) / height;
  if (action === 'down' && (rawX < 0 || rawX > 1 || rawY < 0 || rawY > 1)) return;
  const x = Math.max(0, Math.min(1, rawX));
  const y = Math.max(0, Math.min(1, rawY));
  if (action === 'down') activePointers.add(event.pointerId);

  control({ type: 'pointer', action, x, y, pointerId: event.pointerId });
  if (action === 'up' || action === 'cancel') activePointers.delete(event.pointerId);
}

function onRemoteAudioStream(event: Event): void {
  const stream = (event as CustomEvent<MediaStream | null>).detail;
  if (remoteAudio.value) {
    remoteAudio.value.srcObject = stream;
    if (stream && audioEnabled.value) void remoteAudio.value.play().catch(() => {
      status.value = '请再次点击声音按钮以允许浏览器播放音频';
    });
  }
}

function toggleAudio(): void {
  if (!audioAvailable.value) {
    status.value = '当前 Android 设备或系统不支持 Scrcpy 音频采集';
    return;
  }
  audioEnabled.value = !audioEnabled.value;
  client?.setAudioEnabled(audioEnabled.value);
  if (remoteAudio.value) {
    remoteAudio.value.muted = !audioEnabled.value;
    if (audioEnabled.value) void remoteAudio.value.play().catch(() => {
      status.value = '浏览器阻止了自动播放，请再次点击声音按钮';
    });
    else remoteAudio.value.pause();
  }
}

function onRemoteStream(event: Event): void {
  const stream = (event as CustomEvent<MediaStream>).detail;
  if (remoteVideo.value) remoteVideo.value.srcObject = stream;
  if (backdropVideo.value) backdropVideo.value.srcObject = stream;
}

function onVideoReady(): void {
  status.value = 'WebRTC 视频已连接';
}


function enterAuthenticatedSession(session: AuthSession): void {
  // Authentication controls page access; device discovery must not delay it.
  authenticated.value = true;
  role.value = session.role;
  username.value = session.username;
  defaultDeviceId.value = session.defaultDeviceId || '';

  if (session.role === 'admin') {
    page.value = 'admin';
    return;
  }

  page.value = 'devices';
  void loadUserDevices();
}

async function loadUserDevices(): Promise<void> {
  try {
    const response = await fetch(apiUrl('devices'), { credentials: 'same-origin', cache: 'no-store' });
    if (!response.ok) throw new Error(`读取授权设备失败 (${response.status})`);
    const result = await response.json() as { devices: AndroidDevice[]; defaultDeviceId: string };
    defaultDeviceId.value = result.defaultDeviceId || '';

    // Preserve the existing behavior: a configured default device opens automatically.
    const defaultDevice = result.devices.find(device => device.serial === defaultDeviceId.value);
    if (defaultDevice) {
      selectedDeviceSerial.value = defaultDevice.serial;
      page.value = 'remote';
      await nextTick();
      await start(defaultDevice.serial);
    }
  } catch (error) {
    status.value = error instanceof Error ? error.message : '读取设备列表失败';
  }
}

async function checkAuthentication(): Promise<void> {
  try {
    const session = await getSession();
    enterAuthenticatedSession(session);
  } catch {
    authenticated.value = false;
    role.value = '';
    username.value = '';
    page.value = 'login';
  } finally {
    // Resolve the initial authentication gate without showing a loading message.
    authResolved.value = true;
  }
}

function onAuthenticated(session: AuthSession): void {
  enterAuthenticatedSession(session);
}

async function enterDevice(serial: string): Promise<void> {
  selectedDeviceSerial.value = serial;
  page.value = 'remote';
  await nextTick();
  if (!client) await start(serial);
  else {
    try { await connectDevice(serial); }
    catch (error) { status.value = error instanceof Error ? error.message : 'Android 设备连接失败'; }
  }
}

async function returnToAdmin(): Promise<void> {
  if (devicePollTimer !== undefined) window.clearInterval(devicePollTimer);
  devicePollTimer = undefined;
  decoder?.close(); decoder = undefined;
  audioEnabled.value = false;
  audioAvailable.value = false;
  await client?.disconnect(); client = undefined;
  page.value = 'admin';
}

async function returnToDevices(): Promise<void> {
  if (devicePollTimer !== undefined) window.clearInterval(devicePollTimer);
  devicePollTimer = undefined;
  decoder?.close(); decoder = undefined;
  audioEnabled.value = false;
  audioAvailable.value = false;
  await client?.disconnect(); client = undefined;
  page.value = 'devices';
}

async function signOut(): Promise<void> {
  try {
    await logout();
  } finally {
    authenticated.value = false;
    role.value = ''; username.value = ''; page.value = 'login';
    disposed = true;
    if (devicePollTimer !== undefined) window.clearInterval(devicePollTimer);
    decoder?.close();
    await client?.disconnect();
    client = undefined;
  }
}

onMounted(() => {
  window.addEventListener('remote-video-stream', onRemoteStream);
  window.addEventListener('remote-audio-stream', onRemoteAudioStream);
  void checkAuthentication();
});

onBeforeUnmount(() => {
  disposed = true;
  window.removeEventListener('remote-video-stream', onRemoteStream);
  window.removeEventListener('remote-audio-stream', onRemoteAudioStream);
  if (devicePollTimer !== undefined) window.clearInterval(devicePollTimer);
  decoder?.close();
  // Closing a browser subscription must never stop the backend Scrcpy session.
  void client?.disconnect();
});
</script>

<template>
  <!-- Keep the app visually quiet while the server validates the existing session. -->
  <template v-if="authResolved">
    <Login v-if="!authenticated" @authenticated="onAuthenticated" />
    <AdminDashboard v-else-if="page === 'admin'" :username="username" @select="enterDevice" @logout="signOut" />
    <DeviceSelector v-else-if="page === 'devices'" :username="username" :default-device-id="defaultDeviceId" @select="enterDevice" @logout="signOut" />
    <main v-else-if="page === 'remote'" class="remote" :class="`transport-${transportName}`">
      <section class="screen-stage">
        <video ref="backdropVideo" class="screen-backdrop" autoplay playsinline muted />
        <canvas ref="backdropCanvas" class="screen-backdrop-canvas" aria-hidden="true" />
        <video ref="remoteVideo" class="screen-foreground remote-video" autoplay playsinline muted @loadedmetadata="onVideoReady" />
        <canvas ref="canvas" class="screen-foreground screen-input"
          @pointerdown="event => pointer(event, 'down')" @pointermove="event => pointer(event, 'move')"
          @pointerup="event => pointer(event, 'up')" @pointercancel="event => pointer(event, 'cancel')" />
      </section>
      <audio ref="remoteAudio" autoplay playsinline :muted="!audioEnabled" />
      <header class="remote-header">
        <div class="remote-brand"><strong>DroidCast</strong><span class="connection-state">{{ status }}</span></div>
        <div class="remote-actions">
          <button type="button" class="audio-trigger" :aria-pressed="audioEnabled" :disabled="!audioAvailable" @click="toggleAudio">{{ !audioAvailable ? '声音不可用' : audioEnabled ? '关闭声音' : '开启声音' }}</button>
          <button class="header-trigger" type="button" @click="role === 'admin' ? returnToAdmin() : returnToDevices()">{{ role === 'admin' ? '管理后台' : '设备列表' }}</button>
          <button class="header-trigger logout-trigger" type="button" @click="signOut">退出</button>
        </div>
      </header>
      <form v-if="showKeyboard" class="keyboard-panel" @submit.prevent="sendText"><input v-model="keyboardText" autofocus autocomplete="off" placeholder="输入要发送到 Android 的文字" /><button type="submit" :disabled="!keyboardText">发送</button><button type="button" @click="showKeyboard = false">关闭</button></form>
      <AssistiveTouch @control="control" />
    </main>
  </template>
</template>
