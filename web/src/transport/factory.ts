import type {TransportClient,TransportKind} from './types';import {WebSocketClient} from './websocket';import {WebRTCClient} from './webrtc';
export function createTransport(kind:TransportKind):TransportClient {return kind==='webrtc'?new WebRTCClient():new WebSocketClient();}
