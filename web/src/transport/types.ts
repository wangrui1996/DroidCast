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

export interface TransportClient {
  connect(): Promise<void>;
  disconnect(): Promise<void>;
  sendControl(event: ControlEvent): void;
  setAudioEnabled(enabled: boolean): void;
  onVideoPacket(callback: (packet: VideoPacket) => void): void;
  onStatus?(callback: (message: string) => void): void;
}
