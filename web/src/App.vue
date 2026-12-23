<script setup lang="ts">
import { onMounted, onBeforeUnmount, ref } from 'vue';
import AssistiveTouch from './components/AssistiveTouch.vue';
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
  scrcpyRunning: boolean;
  error?: string;
  devices: AndroidDevice[];
}

interface ServiceConfig {
  transport: TransportKind;
  deviceEnabled: boolean;
}

const canvas = ref<HTMLCanvasElement>();
const remoteVideo = ref<HTMLVideoElement>();
const status = ref('正在初始化');
const transportName = ref<TransportKind>('websocket');
const showKeyboard = ref(false);
const keyboardText = ref('');

let client: TransportClient | undefined;
let decoder: H264CanvasDecoder | undefined;
let devicePollTimer: number | undefined;
let disposed = false;
let deviceConnectPromise: Promise<void> | undefined;
let lastConnectAttempt = 0;
let videoWatchdogTimer: number | undefined;
let videoRecoveryAttempts = 0;
let deviceReady = false;
let videoFrameReady = false;
const VIDEO_FRAME_TIMEOUT_MS = 10_000;
const MAX_VIDEO_RECOVERY_ATTEMPTS = 3;
const activePointers = new Set<number>();
const DEVICE_POLL_INTERVAL_MS = 3_000;
const CONNECT_RETRY_INTERVAL_MS = 5_000;

async function fetchDeviceSnapshot(): Promise<DeviceSnapshot> {
  const response = await fetch(apiUrl('device'), { cache: 'no-store' });
  if (!response.ok) throw new Error(`读取 Android 设备状态失败 (${response.status})`);
  return await response.json() as DeviceSnapshot;
}

async function connectDevice(): Promise<void> {
  if (deviceConnectPromise) return deviceConnectPromise;

  const operation = connectDeviceOnce();
  deviceConnectPromise = operation;
  try {
    await operation;
  } finally {
    if (deviceConnectPromise === operation) deviceConnectPromise = undefined;
  }
}

async function connectDeviceOnce(): Promise<void> {
  const snapshot = await fetchDeviceSnapshot();

  // Always run the backend Connect flow on a fresh page load. Manager.Connect
  // is idempotent: it reuses a healthy Scrcpy session instead of starting a
  // second Android server. This also revalidates the selected device after a
  // browser refresh.
  const authorizedDevices = snapshot.devices.filter(device => device.state === 'device');
  if (authorizedDevices.length === 0) {
    deviceReady = false;
    clearVideoWatchdog();
    const unauthorized = snapshot.devices.some(device => device.state === 'unauthorized');
    status.value = unauthorized
      ? '手机尚未授权，请在 Android 设备上允许 USB 调试'
      : '等待 Android 设备连接';
    if (snapshot.error) console.warn('[device]', snapshot.error);
    return;
  }

  status.value = '正在启动 Android 投屏服务';
  lastConnectAttempt = Date.now();

  const response = await fetch(apiUrl('device/connect'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(snapshot.serial ? { serial: snapshot.serial } : {}),
  });

  const result = await response.json().catch(() => ({})) as DeviceSnapshot & { error?: string };
  if (!response.ok) {
    throw new Error(result.error || `连接 Android 设备失败 (${response.status})`);
  }
  if (result.status !== 'ready' || !result.scrcpyRunning) {
    throw new Error(result.error || 'Scrcpy 会话尚未就绪');
  }

  deviceReady = true;
  status.value = '手机已连接，等待视频画面';
  armVideoWatchdog();
}

function clearVideoWatchdog(): void {
  if (videoWatchdogTimer !== undefined) {
    window.clearTimeout(videoWatchdogTimer);
    videoWatchdogTimer = undefined;
  }
}

function armVideoWatchdog(): void {
  if (disposed || transportName.value !== 'websocket' || !deviceReady || videoFrameReady || videoWatchdogTimer !== undefined) return;

  videoWatchdogTimer = window.setTimeout(async () => {
    videoWatchdogTimer = undefined;
    if (disposed || videoFrameReady || !deviceReady) return;

    if (videoRecoveryAttempts >= MAX_VIDEO_RECOVERY_ATTEMPTS) {
      status.value = '手机已连接，但视频画面恢复失败，请检查 Scrcpy 视频流';
      return;
    }

    videoRecoveryAttempts += 1;
    status.value = `暂未收到手机画面，正在重新建立视频订阅 (${videoRecoveryAttempts}/${MAX_VIDEO_RECOVERY_ATTEMPTS})`;

    try {
      // Recreate only the browser subscription. The backend Connect endpoint
      // owns the Scrcpy lifecycle and is not called during video recovery.
      await client?.disconnect();
      decoder?.resetStream();
      await client?.connect();
      armVideoWatchdog();
    } catch (error) {
      status.value = error instanceof Error
        ? `视频订阅恢复失败：${error.message}`
        : '视频订阅恢复失败';
      armVideoWatchdog();
    }
  }, VIDEO_FRAME_TIMEOUT_MS);
}

async function pollDevice(): Promise<void> {
  if (disposed || deviceConnectPromise) return;

  try {
    const snapshot = await fetchDeviceSnapshot();
    if (snapshot.status === 'ready' && snapshot.scrcpyRunning) {
      deviceReady = true;
      if (!videoFrameReady) armVideoWatchdog();
      return;
    }

    const hasAuthorizedDevice = snapshot.devices.some(device => device.state === 'device');
    if (!hasAuthorizedDevice) {
      deviceReady = false;
      clearVideoWatchdog();
      const unauthorized = snapshot.devices.some(device => device.state === 'unauthorized');
      status.value = unauthorized
        ? '手机尚未授权，请在 Android 设备上允许 USB 调试'
        : '等待 Android 设备连接';
      return;
    }

    if (Date.now() - lastConnectAttempt < CONNECT_RETRY_INTERVAL_MS) return;
    await connectDevice();
  } catch (error) {
    status.value = error instanceof Error ? error.message : 'Android 设备连接失败';
  }
}

async function start(): Promise<void> {
  try {
    const response = await fetch(apiUrl('config'), { cache: 'no-store' });
    if (!response.ok) throw new Error(`读取服务配置失败 (${response.status})`);
    const config = await response.json() as ServiceConfig;
    transportName.value = config.transport;

    client = createTransport(config.transport);
    client.onStatus?.(message => {
      if (disposed) return;
      if (message === '视频通道已连接，等待手机画面') {
        // A new WebSocket subscription starts a fresh decoder timeline. The
        // server replays cached SPS/PPS + IDR before live frames.
        clearVideoWatchdog();
        decoder?.resetStream();
        videoFrameReady = false;
        status.value = message;
        if (deviceReady) armVideoWatchdog();
        return;
      }
      if (message === '视频通道断开，正在自动重连') {
        clearVideoWatchdog();
      }
      status.value = message;
    });

    if (config.transport === 'websocket') {
      if (!canvas.value) throw new Error('Canvas 尚未初始化');
      decoder = new H264CanvasDecoder(canvas.value, message => {
        if (disposed) return;
        if (message === '视频已连接') {
          videoFrameReady = true;
          videoRecoveryAttempts = 0;
          clearVideoWatchdog();
          status.value = '手机画面已显示';
          return;
        }
        status.value = message;
      });
      client.onVideoPacket(packet => decoder?.push(packet));
    }

    // Subscribe before starting a new Scrcpy session so the first codec
    // configuration and keyframe cannot be missed. Existing sessions are
    // supported by the server-side cached SPS/PPS + IDR replay.
    try {
      await client.connect();
    } catch (error) {
      status.value = error instanceof Error ? error.message : '视频通道连接失败';
      // WebSocketClient continues reconnecting in the background. Continue
      // with device initialization so the backend session can still start.
    }

    if (config.deviceEnabled) {
      devicePollTimer = window.setInterval(() => void pollDevice(), DEVICE_POLL_INTERVAL_MS);
      try {
        await connectDevice();
      } catch (error) {
        status.value = error instanceof Error ? error.message : 'Android 设备连接失败';
      }
    } else {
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

function onRemoteStream(event: Event): void {
  const stream = (event as CustomEvent<MediaStream>).detail;
  if (remoteVideo.value) remoteVideo.value.srcObject = stream;
}

function onVideoReady(): void {
  videoFrameReady = true;
  clearVideoWatchdog();
  status.value = 'WebRTC 视频已连接';
}

onMounted(() => {
  window.addEventListener('remote-video-stream', onRemoteStream);
  void start();
});

onBeforeUnmount(() => {
  disposed = true;
  window.removeEventListener('remote-video-stream', onRemoteStream);
  if (devicePollTimer !== undefined) window.clearInterval(devicePollTimer);
  clearVideoWatchdog();
  decoder?.close();
  // Closing a browser subscription must never stop the backend Scrcpy session.
  void client?.disconnect();
});
</script>

<template>
  <main class="remote">
    <video
      ref="remoteVideo"
      class="screen remote-video"
      autoplay
      playsinline
      muted
      @loadedmetadata="onVideoReady"
    />
    <canvas
      ref="canvas"
      class="screen"
      @pointerdown="event => pointer(event, 'down')"
      @pointermove="event => { if (event.buttons) pointer(event, 'move'); }"
      @pointerup="event => pointer(event, 'up')"
      @pointercancel="event => pointer(event, 'cancel')"
    />
    <div class="status">{{ status }} · {{ transportName }}</div>
    <AssistiveTouch @control="control" />
    <form v-if="showKeyboard" class="keyboard-panel" @submit.prevent="sendText">
      <input v-model="keyboardText" autofocus autocomplete="off" placeholder="输入要发送到 Android 的文字" />
      <button type="submit" :disabled="!keyboardText">发送</button>
      <button type="button" @click="showKeyboard = false">关闭</button>
    </form>
  </main>
</template>


