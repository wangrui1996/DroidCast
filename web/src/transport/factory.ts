import type { TransportClient, TransportKind } from './types';
import { WebSocketClient } from './websocket';
import { WebRTCClient, type NativeMediaOutput } from './webrtc';

export function createTransport(kind: TransportKind, media: NativeMediaOutput): TransportClient {
  return kind === 'webrtc' ? new WebRTCClient(media) : new WebSocketClient();
}
