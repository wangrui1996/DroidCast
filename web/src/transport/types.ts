export type TransportKind = 'websocket' | 'webrtc';

export interface ControlEvent {
  type: string;
  x?: number;
  y?: number;
  pointerId?: number;
  action?: string;
  text?: string;
  keyCode?: number;
}

export interface VideoPacket {
  data: Uint8Array;
  /** Presentation timestamp in microseconds. */
  pts: number;
  keyFrame: boolean;
  codec: 'h264';
}

export type AudioState = 'off' | 'starting' | 'waiting' | 'playing' | 'error';
export interface AudioStatus {
  state: AudioState;
  message?: string;
}
export type AudioStatusListener = (status: AudioStatus) => void;

/** Wire protocol is shared by both transport implementations. */
export function audioCommand(enabled: boolean): string {
  return JSON.stringify({ type: 'audio', action: enabled ? 'subscribe' : 'unsubscribe' });
}

export interface TransportClient {
  connect(): Promise<void>;
  disconnect(): Promise<void>;
  sendControl(event: ControlEvent): boolean;
  /** Called directly in the user gesture; resolves after initialization, not
   * after the first audio packet. Playback progress is reported separately. */
  setAudioEnabled(enabled: boolean): Promise<void>;
  onAudioStatus(callback: AudioStatusListener): void;
  onVideoPacket(callback: (packet: VideoPacket) => void): void;
  onStatus?(callback: (message: string) => void): void;
}
