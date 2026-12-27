export interface EncodedAudioPacket {
  data: Uint8Array;
  pts: number;
  sampleRate: number;
  channels: number;
}

// Scrcpy backend advertises Opus 48 kHz stereo in both transports.
const OPUS_CONFIG: AudioDecoderConfig = { codec: 'opus', sampleRate: 48_000, numberOfChannels: 2 };
const START_TIMEOUT_MS = 4000;
const MAX_QUEUE = 24;
const MAX_BUFFER_SECONDS = .25;

function withTimeout<T>(operation: Promise<T>, message: string): Promise<T> {
  return new Promise((resolve, reject) => {
    const timer = window.setTimeout(() => reject(new Error(message)), START_TIMEOUT_MS);
    operation.then(
      value => { window.clearTimeout(timer); resolve(value); },
      error => { window.clearTimeout(timer); reject(error); },
    );
  });
}

/** WebSocket-only audio sink. Only start() may create or resume the context.
 * Packets never create resources or await user activation. */
export class OpusAudioPlayer {
  private context?: AudioContext;
  private decoder?: AudioDecoder;
  private sources = new Set<AudioBufferSourceNode>();
  private nextTime = 0;
  private generation = 0;
  private active = false;
  private playing = false;

  constructor(private readonly onPlaying: () => void, private readonly onError: (error: Error) => void) {}

  async start(): Promise<void> {
    this.stop();
    const generation = this.generation;
    if (!window.isSecureContext) throw new Error('WebSocket 音频需要 HTTPS 安全上下文');
    if (!('AudioDecoder' in window) || !('EncodedAudioChunk' in window) || !('AudioContext' in window)) {
      throw new Error('当前浏览器不支持 WebCodecs Opus 音频，请尝试 WebRTC');
    }
    // No await before resume: this method is invoked in the click handler.
    const context = this.context ??= new AudioContext();
    const resume = context.state === 'running' ? Promise.resolve() : context.resume();
    const capability = Promise.resolve().then(() => AudioDecoder.isConfigSupported(OPUS_CONFIG)).then(support => {
      if (!support.supported) throw new Error('浏览器不支持 48kHz 双声道 Opus 音频，请尝试 WebRTC');
    });
    await withTimeout(Promise.all([resume, capability]),
      '无法激活音频播放，请重新点击开启声音或尝试 WebRTC');
    if (generation !== this.generation) return;
    if (context.state !== 'running') throw new Error('浏览器尚未允许音频播放');

    const decoder = new AudioDecoder({
      output: data => this.output(data, generation),
      error: error => { if (generation === this.generation) this.onError(error); },
    });
    this.decoder = decoder;
    decoder.configure(OPUS_CONFIG);
    this.active = true;
    this.nextTime = context.currentTime + .05;
    context.onstatechange = () => {
      if (this.active && generation === this.generation && context.state !== 'running') {
        this.onError(new Error('音频播放被系统或浏览器暂停，请重新开启声音'));
      }
    };
  }

  push(packet: EncodedAudioPacket): void {
    const decoder = this.decoder;
    if (!this.active || !decoder || decoder.state !== 'configured') return;
    if (packet.sampleRate !== OPUS_CONFIG.sampleRate || packet.channels !== OPUS_CONFIG.numberOfChannels) {
      throw new Error('收到不支持的 Opus 采样率或声道数');
    }
    // Opus packets are independently decodable; avoid growing a live queue.
    if (decoder.decodeQueueSize >= MAX_QUEUE) return;
    decoder.decode(new EncodedAudioChunk({ type: 'key', timestamp: packet.pts, data: packet.data.slice().buffer as ArrayBuffer }));
  }

  private output(data: AudioData, generation: number): void {
    try {
      const context = this.context;
      if (!this.active || generation !== this.generation || !context || context.state !== 'running') return;
      if (this.nextTime > context.currentTime + MAX_BUFFER_SECONDS) return;
      const buffer = context.createBuffer(data.numberOfChannels, data.numberOfFrames, data.sampleRate);
      for (let channel = 0; channel < data.numberOfChannels; channel++) {
        const plane = new Float32Array(data.numberOfFrames);
        data.copyTo(plane, { planeIndex: channel, format: 'f32-planar' });
        buffer.copyToChannel(plane, channel);
      }
      const source = context.createBufferSource();
      source.buffer = buffer;
      source.connect(context.destination);
      const startAt = Math.max(context.currentTime + .01, this.nextTime);
      this.sources.add(source);
      source.onended = () => { this.sources.delete(source); source.disconnect(); };
      source.start(startAt);
      this.nextTime = startAt + buffer.duration;
      if (!this.playing) { this.playing = true; this.onPlaying(); }
    } catch (error) {
      if (generation === this.generation) {
        this.onError(error instanceof Error ? error : new Error('音频输出失败'));
      }
    } finally {
      data.close();
    }
  }

  /** Reconnect keeps the unlocked context but discards the previous queue. */
  resetStream(): void {
    this.clearSources();
    this.playing = false;
    if (this.active && this.decoder?.state === 'configured') {
      this.decoder.reset();
      this.decoder.configure(OPUS_CONFIG);
    }
  }

  private clearSources() {
    for (const source of this.sources) {
      source.onended = null;
      try { source.stop(); } catch { /* already ended */ }
      source.disconnect();
    }
    this.sources.clear();
    this.nextTime = this.context ? this.context.currentTime + .05 : 0;
  }

  stop(): void {
    ++this.generation;
    this.active = this.playing = false;
    this.clearSources();
    if (this.context) this.context.onstatechange = null;
    if (this.decoder?.state !== 'closed') this.decoder?.close();
    this.decoder = undefined;
  }

  async close(): Promise<void> {
    this.stop();
    const context = this.context;
    this.context = undefined;
    if (context && context.state !== 'closed') await context.close();
  }
}
