<script setup lang="ts">
import { computed, onMounted, onBeforeUnmount, nextTick, ref } from 'vue';
import { useDeviceUnlock, type UnlockState } from './composables/useDeviceUnlock';
import AssistiveTouch from './components/AssistiveTouch.vue';
import KeyboardPanel from './components/KeyboardPanel.vue';
import RemoteHeader from './components/RemoteHeader.vue';
import { useVisualViewport } from './composables/useVisualViewport';
import { useProjectionLayout } from './composables/useProjectionLayout';
import Login from './components/Login.vue';
import AdminDashboard from './components/AdminDashboard.vue';
import DeviceSelector from './components/DeviceSelector.vue';
import type { AuthSession } from './api/auth';
import { getSession, logout } from './api/auth';
import { createTransport } from './transport/factory';
import type { AudioStatus, ControlEvent, TransportClient, TransportKind } from './transport/types';
import { apiUrl } from './config/runtime';
import { H264CanvasDecoder } from './video/decoder';

interface AndroidDevice {
  serial: string;
  state: string;
  model?: string;
  connectionType?: string;
}

interface DeviceSnapshot {
  unlock?: UnlockState;
  unlockEnabled?: boolean;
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

const remoteStage = ref<HTMLElement>();
const projectionStage = ref<HTMLElement>();
const canvas = ref<HTMLCanvasElement>();
const remoteVideo = ref<HTMLVideoElement>();
const backdropVideo = ref<HTMLVideoElement>();
const backdropCanvas = ref<HTMLCanvasElement>();
const remoteAudio = ref<HTMLAudioElement>();
const audioPlayback = ref<AudioStatus>({ state: 'off' });
const audioAvailable = ref(false);
const status = ref('正在初始化');
const unlock = useDeviceUnlock();
const { busy, sensitive, enabled: unlockEnabled } = unlock;
const privateInput = ref(false);
const displayStatus = computed(() => unlock.message.value || status.value);
const authResolved = ref(false);
const authenticated = ref(false);
const role = ref('');
const username = ref('');
const page = ref<'login' | 'admin' | 'devices' | 'remote'>('login');
const defaultDeviceId = ref('');
const selectedDeviceSerial = ref('');
const transportName = ref<TransportKind>('websocket');
const showKeyboard = ref(false);
const keyboardPanel = ref<InstanceType<typeof KeyboardPanel>>();
const isRemote = computed(() => page.value === 'remote');
const { mobile, style: viewportStyle, keyboardActive, visibleViewport } = useVisualViewport(isRemote, showKeyboard, remoteStage);
const projection = useProjectionLayout(projectionStage, visibleViewport, viewportStyle);
const { style: frameStyle, frame: fittedFrame, uiInsets } = projection;
const audioEnabled = computed(() => ['starting', 'waiting', 'playing'].includes(audioPlayback.value.state));
const audioLabel = computed(() => !audioAvailable.value ? '声音不可用' : audioEnabled.value ? '关闭声音' : '开启声音');
const audioStatus = computed(() => {
  const playback = audioPlayback.value;
  if (playback.message) return playback.message;
  return { off: '', starting: '正在开启声音', waiting: '等待音频播放', playing: '音频播放中', error: '声音开启失败' }[playback.state];
});
const returnLabel = computed(() => role.value === 'admin' ? '管理后台' : '设备列表');
const fullscreenAvailable = document.fullscreenEnabled && typeof document.documentElement.requestFullscreen === 'function';

let client: TransportClient | undefined;
let decoder: H264CanvasDecoder | undefined;
let devicePollTimer: number | undefined;
let disposed = false;
let deviceConnectPromise: Promise<void> | undefined;
let lastConnectAttempt = 0;
let remoteGeneration = 0;
const activePointers = new Set<number>();
let pollSequence = 0;
function schedulePoll(serial: string, generation: number, delay: number) {
  const sequence = ++pollSequence;
  window.clearTimeout(devicePollTimer);
  devicePollTimer = window.setTimeout(async () => {
    if (generation !== remoteGeneration || disposed || !isRemote.value) return;
    await pollDevice(serial, sequence);
    if (sequence === pollSequence && generation === remoteGeneration && !disposed && isRemote.value)
      schedulePoll(serial, generation, unlock.delay.value);
  }, delay);
}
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
  const generation = remoteGeneration;
  const snapshot = await fetchDeviceSnapshot();
  if (generation !== remoteGeneration || !isRemote.value) return;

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
    if (generation !== remoteGeneration || !isRemote.value) return;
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
  if (generation !== remoteGeneration || !isRemote.value) return;
  if (!response.ok) {
    throw new Error(result.error || `连接 Android 设备失败 (${response.status})`);
  }
  updateAudioAvailability(result.audioAvailable === true);
  if (result.status !== 'ready' || !result.scrcpyRunning) {
    throw new Error(result.error || 'Scrcpy 会话尚未就绪');
  }

  unlock.update(result.unlockEnabled === true, result.unlock);
  status.value = result.activeQuality ? `手机已连接 · ${result.activeQuality} · 等待视频画面` : '手机已连接，等待视频画面';
}

async function pollDevice(serial: string, sequence: number): Promise<void> {
  if (disposed || deviceConnectPromise || !isRemote.value) return;
  const generation = remoteGeneration;

  try {
    const snapshot = await fetchDeviceSnapshot();
    if (generation !== remoteGeneration || !isRemote.value) return;
    if (sequence !== pollSequence) return;
    updateAudioAvailability(snapshot.audioAvailable === true);
    if (snapshot.deviceId === serial && snapshot.scrcpyRunning) {
      unlock.update(snapshot.unlockEnabled === true, snapshot.unlock);
    } else unlock.reset();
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
    if (generation === remoteGeneration) status.value = error instanceof Error ? error.message : 'Android 设备连接失败';
  }
}

async function start(serial: string): Promise<void> {
  const generation = ++remoteGeneration;
  try {
    const response = await fetch(apiUrl('config'), { cache: 'no-store', credentials: 'same-origin' });
    if (!response.ok) throw new Error(`读取服务配置失败 (${response.status})`);
    const config = await response.json() as ServiceConfig;
    if (generation !== remoteGeneration || !isRemote.value) return;
    projection.clearSource();
    transportName.value = config.transport;
    if (!remoteAudio.value) throw new Error('音频输出未初始化');
    const transport: TransportClient = createTransport(config.transport, {
      audio: remoteAudio.value,
      video: stream => { if (client === transport && isRemote.value) onRemoteStream(stream); },
    });
    client = transport;
    transport.onStatus?.(message => {
      if (!disposed && client === transport) status.value = message;
    });
    transport.onAudioStatus(playback => {
      if (!disposed && client === transport && isRemote.value) audioPlayback.value = playback;
    });

    if (config.transport === 'websocket') {
      if (!canvas.value) throw new Error('Canvas 尚未初始化');
      decoder = new H264CanvasDecoder(canvas.value, message => {
        if (!disposed && client === transport) status.value = message;
      }, backdropCanvas.value, (width, height) => {
        if (client === transport && isRemote.value) projection.setSource(width, height);
      });
      transport.onVideoPacket(packet => { if (client === transport) decoder?.push(packet); });
    }

    if (config.deviceEnabled) {
      schedulePoll(serial, generation, 500);
      try {
        await connectDevice(serial);
      } catch (error) {
        if (generation === remoteGeneration) status.value = error instanceof Error ? error.message : 'Android 设备连接失败';
        return;
      }
    }

    // The backend has selected/validated the Scrcpy profile first. Both
    // transports replay cached SPS/PPS + IDR, so subscribing afterwards does
    // not lose the first video frame and prevents unauthorized quality access.
    try {
      if (generation !== remoteGeneration || client !== transport || !isRemote.value) return;
      await transport.connect();
    } catch (error) {
      if (generation === remoteGeneration) status.value = error instanceof Error ? error.message : '视频通道连接失败';
      // WebSocketClient continues reconnecting in the background.
    }

    if (generation !== remoteGeneration || client !== transport) return;
    if (!config.deviceEnabled) {
      status.value = '视频通道已连接 · 设备服务未启用';
    }
  } catch (error) {
    if (generation === remoteGeneration) status.value = error instanceof Error ? error.message : '初始化失败';
  }
}

function control(controlEvent: ControlEvent): void {
  if (controlEvent.type === 'system' && controlEvent.action === 'unlock') {
    if (!unlockEnabled.value || busy.value) return;
    if (!client?.sendControl(controlEvent)) {
      status.value = '控制通道尚未连接，请稍后再试';
      return;
    }
    showKeyboard.value = false;
    unlock.begin();
    schedulePoll(selectedDeviceSerial.value, remoteGeneration, 350);
    return;
  }
  if (controlEvent.type === 'system' && controlEvent.action === 'keyboard') {
    if (showKeyboard.value) showKeyboard.value = false;
    else {
      privateInput.value = sensitive.value;
      if (busy.value) client?.sendControl({ type: 'system', action: 'cancel_unlock' });
      showKeyboard.value = true;
      keyboardPanel.value?.focus();
    }
    return;
  }
  if (controlEvent.type === 'system' && controlEvent.action === 'fullscreen') {
    const operation = document.fullscreenElement
      ? document.exitFullscreen?.() : document.documentElement.requestFullscreen?.();
    void operation?.catch(() => { status.value = '当前浏览器无法切换全屏'; });
    return;
  }
  if (!busy.value || controlEvent.action === 'power') client?.sendControl(controlEvent);
}

function sendText(text: string): void {
  if (text && !busy.value) client?.sendControl({ type: 'text', text });
}

function pointer(event: PointerEvent, action: string): void {
  const element = canvas.value;
  if (!element || !fittedFrame.value) return;
  if (action !== 'down' && !activePointers.has(event.pointerId)) return;

  // Both the displayed image and the touch surface share the same fitted
  // rectangle, so there is no second aspect-ratio calculation.
  const rect = element.getBoundingClientRect();
  if (!rect.width || !rect.height) return;
  const rawX = (event.clientX - rect.left) / rect.width;
  const rawY = (event.clientY - rect.top) / rect.height;
  if (action === 'down' && (rawX < 0 || rawX > 1 || rawY < 0 || rawY > 1)) return;
  if (action === 'down') {
    if (!element.hasPointerCapture(event.pointerId)) element.setPointerCapture(event.pointerId);
    activePointers.add(event.pointerId);
  }
  const x = Math.max(0, Math.min(1, rawX));
  const y = Math.max(0, Math.min(1, rawY));
  control({ type: 'pointer', action, x, y, pointerId: event.pointerId });
  if (action === 'up' || action === 'cancel') activePointers.delete(event.pointerId);
}

function updateAudioAvailability(available: boolean): void {
  audioAvailable.value = available;
  if (!available && audioEnabled.value) void client?.setAudioEnabled(false);
}

function toggleAudio(): void {
  if (!audioAvailable.value || !client) return;
  // Invoke inside the original click, without nextTick/await before audio
  // activation. Transport-specific status reflects real initialization.
  const transport = client;
  void transport.setAudioEnabled(!audioEnabled.value).catch(error => {
    if (client === transport) audioPlayback.value = {
      state: 'error', message: error instanceof Error ? error.message : '音频播放失败',
    };
  });
}

function onRemoteStream(stream: MediaStream): void {
  projection.clearSource();
  if (remoteVideo.value) remoteVideo.value.srcObject = stream;
  if (backdropVideo.value) backdropVideo.value.srcObject = stream;
}

function onVideoReady(): void {
  const video = remoteVideo.value;
  if (transportName.value !== 'webrtc' || !video?.videoWidth || !video.videoHeight) return;
  projection.setSource(video.videoWidth, video.videoHeight);
  status.value = 'WebRTC 视频已连接';
}


function enterAuthenticatedSession(session: AuthSession): void {
  // Authentication controls page access; device discovery must not delay it.
  disposed = false;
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
    if (!authenticated.value || page.value !== 'devices') return;
    defaultDeviceId.value = result.defaultDeviceId || '';

    // Preserve the existing behavior: a configured default device opens automatically.
    const defaultDevice = result.devices.find(device => device.serial === defaultDeviceId.value);
    if (defaultDevice) {
      await enterDevice(defaultDevice.serial);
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
  // Release focus left by the previous page (e.g. the login keyboard).
  if (mobile.value) {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
    // Reset the old page while it is still scrollable, before locking it.
    window.scrollTo(0, 0);
  }
  selectedDeviceSerial.value = serial;
  page.value = 'remote';
  await nextTick();
  // The projection locks document scrolling. Reset the previous page's
  // scroll position only after the new DOM and scroll lock are in place.
  if (mobile.value) window.scrollTo(0, 0);
  if (!client) await start(serial);
  else {
    try { await connectDevice(serial); }
    catch (error) { status.value = error instanceof Error ? error.message : 'Android 设备连接失败'; }
  }
}

async function stopRemote(): Promise<void> {
  ++remoteGeneration;
  unlock.reset();
  if (devicePollTimer !== undefined) window.clearTimeout(devicePollTimer);
  devicePollTimer = undefined;
  deviceConnectPromise = undefined;
  showKeyboard.value = false;
  activePointers.clear();
  projection.clearSource();
  decoder?.close();
  decoder = undefined;
  const transport = client;
  client = undefined;
  audioPlayback.value = { state: 'off' };
  audioAvailable.value = false;
  lastConnectAttempt = 0;
  await transport?.disconnect().catch(error => console.warn('[transport] disconnect failed', error));
}

async function returnToMenu(): Promise<void> {
  await stopRemote();
  page.value = role.value === 'admin' ? 'admin' : 'devices';
}

async function signOut(): Promise<void> {
  try {
    await logout();
  } finally {
    disposed = true;
    await stopRemote();
    authenticated.value = false;
    role.value = ''; username.value = ''; page.value = 'login';
  }
}

onMounted(() => { void checkAuthentication(); });
onBeforeUnmount(() => {
  disposed = true;
  // Closing a browser subscription must never stop the backend Scrcpy session.
  void stopRemote();
});
</script>

<template>
  <!-- Keep the app visually quiet while the server validates the existing session. -->
  <template v-if="authResolved">
    <Login v-if="!authenticated" @authenticated="onAuthenticated" />
    <AdminDashboard v-else-if="page === 'admin'" :username="username" @select="enterDevice" @logout="signOut" />
    <DeviceSelector v-else-if="page === 'devices'" :username="username" :default-device-id="defaultDeviceId" @select="enterDevice" @logout="signOut" />
    <main v-else-if="page === 'remote'" ref="remoteStage" class="remote"
      :class="[`transport-${transportName}`, { 'remote-mobile': mobile, 'remote-viewport-adjusted': !!viewportStyle, 'remote-keyboard-active': keyboardActive }]"
      :style="[viewportStyle, uiInsets]">
      <section ref="projectionStage" class="screen-stage">
        <video ref="backdropVideo" class="screen-backdrop" autoplay playsinline muted />
        <canvas ref="backdropCanvas" class="screen-backdrop-canvas" aria-hidden="true" />
        <video ref="remoteVideo" class="screen-foreground remote-video" :style="frameStyle" autoplay playsinline muted @loadedmetadata="onVideoReady" @resize="onVideoReady" />
        <canvas ref="canvas" class="screen-foreground screen-input" :style="frameStyle"
          @pointerdown="event => pointer(event, 'down')" @pointermove="event => pointer(event, 'move')"
          @pointerup="event => pointer(event, 'up')" @pointercancel="event => pointer(event, 'cancel')" />
        <KeyboardPanel ref="keyboardPanel" :visible="showKeyboard" :sensitive="privateInput || sensitive" :busy="busy" @send="sendText" @close="showKeyboard = false" />
      </section>
      <audio ref="remoteAudio" playsinline muted />
      <RemoteHeader :status="displayStatus" :audio-status="audioStatus" :audio-label="audioLabel"
        :audio-enabled="audioEnabled" :audio-available="audioAvailable" :return-label="returnLabel"
        @audio="toggleAudio" @back="returnToMenu" @logout="signOut" />
      <AssistiveTouch :unlock-enabled="unlockEnabled" :unlock-busy="busy" :mobile="mobile" :keyboard-open="showKeyboard" :status="displayStatus"
        :audio-status="audioStatus" :audio-label="audioLabel" :audio-enabled="audioEnabled"
        :audio-available="audioAvailable" :return-label="returnLabel" :fullscreen-available="fullscreenAvailable"
        @control="control" @audio="toggleAudio" @back="returnToMenu" @logout="signOut" />
      <div v-if="mobile && audioPlayback.state === 'error'" class="remote-audio-error" role="alert">
        {{ audioStatus }} <button type="button" aria-label="关闭音频提示" @click="audioPlayback = { state: 'off' }">×</button>
      </div>
    </main>
  </template>
</template>
