import type { AudioStatusListener, ControlEvent, TransportClient, VideoPacket } from './types';
import { audioCommand } from './types';
import { websocketUrl } from '../config/runtime';
import { OpusAudioPlayer } from './audio';

const HEADER_SIZE = 20;
const MAGIC = [0x52, 0x43, 0x56, 0x31]; // "RCV1"
const VERSION = 1;
const CODEC_H264 = 1;
const FLAG_KEY_FRAME = 0x01;
const AUDIO_HEADER_SIZE = 24;
const CONNECT_TIMEOUT_MS = 10_000;
const MAX_RECONNECT_DELAY_MS = 15_000;

function parseVideoMessage(buffer: ArrayBuffer): VideoPacket {
  if (buffer.byteLength < HEADER_SIZE) {
    throw new Error('Invalid video packet: header is truncated');
  }

  const bytes = new Uint8Array(buffer);
  for (let i = 0; i < MAGIC.length; i += 1) {
    if (bytes[i] !== MAGIC[i]) throw new Error('Invalid video packet: bad magic');
  }

  const view = new DataView(buffer);
  if (view.getUint8(4) !== VERSION) {
    throw new Error(`Unsupported video packet version: ${view.getUint8(4)}`);
  }
  if (view.getUint8(5) !== CODEC_H264) {
    throw new Error(`Unsupported video codec: ${view.getUint8(5)}`);
  }

  const flags = view.getUint8(6);
  const pts = Number(view.getBigUint64(8, false));
  const payloadLength = view.getUint32(16, false);
  if (payloadLength === 0 || payloadLength !== buffer.byteLength - HEADER_SIZE) {
    throw new Error('Invalid video packet: payload length mismatch');
  }

  return {
    data: bytes.slice(HEADER_SIZE),
    pts,
    keyFrame: (flags & FLAG_KEY_FRAME) !== 0,
    codec: 'h264',
  };
}

export class WebSocketClient implements TransportClient {
  private socket?: WebSocket;
  private callback?: (packet: VideoPacket) => void;
  private statusCallback?: (message: string) => void;
  private closedByClient = false;
  private reconnectTimer?: number;
  private reconnectDelay = 1_000;
  private opening?: Promise<void>;
  private audioEnabled = false;
  private audioReady = false;
  private audioGeneration = 0;
  private audioStatus?: AudioStatusListener;
  private audioPlayer = new OpusAudioPlayer(
    () => { if (this.audioReady) this.audioStatus?.({ state: 'playing' }); },
    error => this.failAudio(error),
  );

  async connect(): Promise<void> {
    if (this.socket?.readyState === WebSocket.OPEN) return;
    if (this.opening) return this.opening;

    this.closedByClient = false;
    const opening = this.openSocket();
    this.opening = opening;
    try {
      await opening;
    } finally {
      if (this.opening === opening) this.opening = undefined;
    }
  }

  private openSocket(): Promise<void> {
    return new Promise<void>((resolve, reject) => {
      const socket = new WebSocket(websocketUrl('ws'));
      this.socket = socket;
      socket.binaryType = 'arraybuffer';

      let opened = false;
      const timeout = window.setTimeout(() => {
        socket.close();
        if (!opened) reject(new Error('WebSocket connection timed out'));
      }, CONNECT_TIMEOUT_MS);

      socket.onopen = () => {
        if (this.socket !== socket || this.closedByClient) { socket.close(); reject(new Error('WebSocket connection cancelled')); return; }
        opened = true;
        window.clearTimeout(timeout);
        this.reconnectDelay = 1_000;
        this.statusCallback?.('视频通道已连接，等待手机画面');
        if (this.audioReady) {
          try { this.sendAudioCommand(true); this.audioStatus?.({ state: 'waiting' }); }
          catch (error) { this.failAudio(error); }
        }
        resolve();
      };

      socket.onmessage = event => {
        if (this.socket !== socket || !(event.data instanceof ArrayBuffer)) return;
        const bytes = new Uint8Array(event.data);
        if (bytes.byteLength >= 4 && bytes[0] === 0x52 && bytes[1] === 0x43 && bytes[2] === 0x41 && bytes[3] === 0x31) {
          this.handleAudioMessage(event.data);
          return;
        }
        try {
          this.callback?.(parseVideoMessage(event.data));
        } catch (error) {
          console.error('[transport] invalid video packet', error);
        }
      };

      socket.onerror = () => {
        if (!opened) {
          window.clearTimeout(timeout);
          reject(new Error('WebSocket connection failed'));
        }
      };

      socket.onclose = () => {
        window.clearTimeout(timeout);
        if (!opened) reject(new Error('WebSocket connection closed before opening'));
        if (this.socket !== socket) return;
        this.socket = undefined;
        if (!this.closedByClient && this.audioReady) {
          try {
            this.audioPlayer.resetStream();
            this.audioStatus?.({ state: 'waiting', message: '等待音频重新连接' });
          } catch (error) { this.failAudio(error); }
        }
        if (!this.closedByClient) {
          this.statusCallback?.('视频通道断开，正在自动重连');
          this.scheduleReconnect();
        }
      };
    });
  }

  private scheduleReconnect(): void {
    if (this.closedByClient || this.reconnectTimer !== undefined) return;
    const delay = this.reconnectDelay;
    this.reconnectDelay = Math.min(this.reconnectDelay * 2, MAX_RECONNECT_DELAY_MS);
    this.reconnectTimer = window.setTimeout(() => {
      this.reconnectTimer = undefined;
      void this.connect().catch(error => {
        this.statusCallback?.(
          error instanceof Error ? `视频通道重连失败：${error.message}` : '视频通道重连失败',
        );
      });
    }, delay);
  }

  async disconnect(): Promise<void> {
    this.closedByClient = true;
    this.disableAudio();
    if (this.reconnectTimer !== undefined) {
      window.clearTimeout(this.reconnectTimer);
      this.reconnectTimer = undefined;
    }
    const socket = this.socket;
    this.socket = undefined;
    if (socket && socket.readyState < WebSocket.CLOSING) socket.close(1000, 'client disconnect');
    await this.audioPlayer.close();
  }

  private handleAudioMessage(buffer: ArrayBuffer): void {
    if (!this.audioReady) return;
    try {
      if (buffer.byteLength < AUDIO_HEADER_SIZE) throw new Error('音频数据头不完整');
      const view = new DataView(buffer);
      if (view.getUint8(4) !== 1 || view.getUint8(5) !== 1) throw new Error('不支持的音频数据格式');
      const sampleRate = view.getUint32(8, false);
      const pts = Number(view.getBigUint64(12, false));
      const size = view.getUint32(20, false);
      if (!size || size !== buffer.byteLength - AUDIO_HEADER_SIZE) throw new Error('音频数据长度错误');
      this.audioPlayer.push({
        data: new Uint8Array(buffer, AUDIO_HEADER_SIZE, size),
        pts, sampleRate, channels: view.getUint8(6),
      });
    } catch (error) {
      this.failAudio(error);
    }
  }

  private sendAudioCommand(enabled: boolean): void {
    if (this.socket?.readyState === WebSocket.OPEN) this.socket.send(audioCommand(enabled));
  }

  private disableAudio(): void {
    ++this.audioGeneration;
    this.audioEnabled = this.audioReady = false;
    this.audioPlayer.stop();
    try { this.sendAudioCommand(false); } catch (error) { console.warn('[audio] unsubscribe failed', error); }
    this.audioStatus?.({ state: 'off' });
  }

  private failAudio(error: unknown): void {
    if (!this.audioEnabled) return;
    this.disableAudio();
    void this.audioPlayer.close().catch(cause => console.warn('[audio] close failed', cause));
    const message = error instanceof Error ? error.message : '音频处理失败';
    console.error('[audio]', error);
    this.audioStatus?.({ state: 'error', message });
  }

  async setAudioEnabled(enabled: boolean): Promise<void> {
    if (!enabled) { this.disableAudio(); return; }
    if (this.audioEnabled) return;
    this.audioEnabled = true;
    const generation = ++this.audioGeneration;
    this.audioStatus?.({ state: 'starting' });
    try {
      await this.audioPlayer.start();
      if (generation !== this.audioGeneration) return;
      this.audioReady = true;
      this.audioStatus?.({ state: 'waiting' });
      this.sendAudioCommand(true);
    } catch (error) {
      if (generation === this.audioGeneration) this.failAudio(error);
    }
  }

  onAudioStatus(callback: AudioStatusListener): void { this.audioStatus = callback; }

  sendControl(event: ControlEvent): boolean {
    if (this.socket?.readyState === WebSocket.OPEN) {
      this.socket.send(JSON.stringify(event));
      return true;
    }
    return false;
  }

  onVideoPacket(callback: (packet: VideoPacket) => void): void {
    this.callback = callback;
  }

  onStatus(callback: (message: string) => void): void {
    this.statusCallback = callback;
  }
}
