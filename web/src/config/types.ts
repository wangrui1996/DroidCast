export type RuntimeMode = 'production' | 'codeserver';

export interface RuntimeConfig {
  mode: RuntimeMode;
  basePath: string;
  apiBase: string;
}

export interface SystemRuntimeSettings { originCheckEnabled: boolean; allowedOrigins: string[]; videoTransport: 'websocket' | 'webrtc'; }
