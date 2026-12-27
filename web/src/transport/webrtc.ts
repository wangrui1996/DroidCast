import type { AudioStatusListener, ControlEvent, TransportClient, VideoPacket } from './types';
import { audioCommand } from './types';
import { apiUrl } from '../config/runtime';

export interface NativeMediaOutput {
  audio: HTMLAudioElement;
  video: (stream: MediaStream) => void;
}

/** Browser-native decoding; the media element is owned by this transport,
 * not the generic page-level audio button. */
export class WebRTCClient implements TransportClient {
  private pc?: RTCPeerConnection;
  private dc?: RTCDataChannel;
  private connectionAbort?: AbortController;
  private audioTrack?: MediaStreamTrack;
  private audioEnabled = false;
  private playbackStarted = false;
  private audioGeneration = 0;
  private audioStatus?: AudioStatusListener;

  constructor(private readonly media: NativeMediaOutput) {}

  async connect(): Promise<void> {
    if (this.pc) return;
    const abort = this.connectionAbort = new AbortController();
    const pc = this.pc = new RTCPeerConnection();
    pc.addTransceiver('video', { direction: 'recvonly' });
    const audioReceiver = pc.addTransceiver('audio', { direction: 'recvonly' }).receiver;
    const dc = this.dc = pc.createDataChannel('control');
    dc.onopen = () => {
      if (this.dc !== dc || !this.audioEnabled) return;
      try { this.sendAudioCommand(true); } catch (error) { this.failAudio(error); }
    };
    dc.onclose = () => { if (this.dc === dc && this.audioEnabled) this.failAudio(new Error('音频控制通道已断开')); };
    pc.ontrack = event => {
      if (this.pc !== pc) return;
      if (event.track.kind === 'audio') this.attachAudio(event.track);
      else this.media.video(event.streams[0] ?? new MediaStream([event.track]));
    };
    try {
      const offer = await pc.createOffer();
      await pc.setLocalDescription(offer);
      await this.waitForIce(pc, abort.signal);
      if (this.pc !== pc) return;
      const response = await fetch(apiUrl('webrtc/offer'), {
        method: 'POST', credentials: 'same-origin', signal: abort.signal,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ type: 'offer', sdp: pc.localDescription?.sdp }),
      });
      if (!response.ok) throw new Error('WebRTC 信令失败');
      const answer = await response.json();
      if (this.pc !== pc) return;
      await pc.setRemoteDescription(answer);
      if (this.pc === pc && !this.audioTrack) this.attachAudio(audioReceiver.track);
    } catch (error) {
      if (this.pc === pc) await this.disconnect();
      throw error;
    }
  }

  private waitForIce(pc: RTCPeerConnection, signal: AbortSignal): Promise<void> {
    if (signal.aborted) return Promise.reject(new Error('WebRTC 连接已取消'));
    if (pc.iceGatheringState === 'complete') return Promise.resolve();
    return new Promise((resolve, reject) => {
      const finish = (error?: Error) => {
        window.clearTimeout(timer);
        pc.removeEventListener('icegatheringstatechange', check);
        signal.removeEventListener('abort', cancelled);
        if (error) reject(error); else resolve();
      };
      const check = () => { if (pc.iceGatheringState === 'complete') finish(); };
      const cancelled = () => finish(new Error('WebRTC 连接已取消'));
      const timer = window.setTimeout(() => finish(new Error('WebRTC ICE 收集超时')), 10000);
      pc.addEventListener('icegatheringstatechange', check);
      signal.addEventListener('abort', cancelled, { once: true });
      check();
    });
  }

  private attachAudio(track: MediaStreamTrack): void {
    if (this.audioTrack === track) return;
    if (this.audioEnabled) this.disableAudio();
    this.detachTrack();
    this.audioTrack = track;
    this.media.audio.muted = true;
    this.media.audio.srcObject = new MediaStream([track]);
    track.onunmute = () => this.reportPlayback();
    track.onmute = () => {
      if (this.audioEnabled) this.audioStatus?.({ state: 'waiting' });
    };
    track.onended = () => this.failAudio(new Error('远程音频轨道已结束'));
  }

  private detachTrack(): void {
    if (this.audioTrack) {
      this.audioTrack.onmute = this.audioTrack.onunmute = this.audioTrack.onended = null;
      this.audioTrack = undefined;
    }
  }

  private reportPlayback(): void {
    if (this.audioEnabled && this.playbackStarted && this.audioTrack && !this.audioTrack.muted) {
      this.audioStatus?.({ state: 'playing' });
    }
  }

  private sendAudioCommand(enabled: boolean): void {
    if (this.dc?.readyState === 'open') this.dc.send(audioCommand(enabled));
  }

  private disableAudio(): void {
    ++this.audioGeneration;
    this.audioEnabled = this.playbackStarted = false;
    this.media.audio.muted = true;
    this.media.audio.pause();
    try { this.sendAudioCommand(false); } catch (error) { console.warn('[audio] unsubscribe failed', error); }
    this.audioStatus?.({ state: 'off' });
  }

  private failAudio(error: unknown): void {
    if (!this.audioEnabled) return;
    this.disableAudio();
    this.audioStatus?.({ state: 'error', message: error instanceof Error ? error.message : '音频播放失败' });
    console.error('[audio]', error);
  }

  async setAudioEnabled(enabled: boolean): Promise<void> {
    if (!enabled) { this.disableAudio(); return; }
    if (this.audioEnabled) return;
    if (!this.dc || ['closing', 'closed'].includes(this.dc.readyState) || !this.audioTrack || this.audioTrack.readyState === 'ended' || !this.media.audio.srcObject) {
      this.audioStatus?.({ state: 'error', message: '远程音频轨道尚未就绪，请稍后重试' });
      return;
    }
    this.audioEnabled = true;
    this.playbackStarted = false;
    const generation = ++this.audioGeneration;
    this.audioStatus?.({ state: 'starting' });
    try {
      this.media.audio.muted = false;
      // play() must run within the click gesture. Do NOT await play before
      // subscribing: playback can wait for the first incoming media packet.
      const playback = this.media.audio.play();
      this.audioStatus?.({ state: 'waiting' });
      this.sendAudioCommand(true);
      void playback.then(() => {
        if (generation !== this.audioGeneration) return;
        this.playbackStarted = true;
        this.reportPlayback();
      }).catch(error => {
        if (generation === this.audioGeneration) this.failAudio(error);
      });
    } catch (error) {
      if (generation === this.audioGeneration) this.failAudio(error);
    }
  }

  async disconnect(): Promise<void> {
    this.disableAudio();
    this.connectionAbort?.abort();
    this.connectionAbort = undefined;
    const dc = this.dc, pc = this.pc;
    this.dc = undefined; this.pc = undefined;
    dc?.close(); pc?.close();
    this.detachTrack();
    this.media.audio.srcObject = null;
  }

  onAudioStatus(callback: AudioStatusListener): void { this.audioStatus = callback; }
  sendControl(event: ControlEvent): boolean {
    if (this.dc?.readyState !== 'open') return false;
    this.dc.send(JSON.stringify(event));
    return true;
  }
  onVideoPacket(_callback: (packet: VideoPacket) => void): void { /* native video element */ }
}
