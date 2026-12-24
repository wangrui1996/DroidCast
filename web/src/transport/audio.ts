export interface EncodedAudioPacket {
  data: Uint8Array;
  pts: number;
  sampleRate: number;
  channels: number;
}

export class OpusAudioPlayer {
  private context?: AudioContext;
  private decoder?: AudioDecoder;
  private nextTime = 0;
  private configured = '';

  async push(packet: EncodedAudioPacket): Promise<void> {
    if (!('AudioDecoder' in window) || !('EncodedAudioChunk' in window)) {
      throw new Error('当前浏览器不支持 WebCodecs Opus 音频解码');
    }
    if (!this.context) this.context = new AudioContext();
    if (this.context.state === 'suspended') await this.context.resume();
    const key = `${packet.sampleRate}/${packet.channels}`;
    if (!this.decoder || this.configured !== key) {
      this.decoder?.close();
      this.decoder = new AudioDecoder({
        output: data => this.output(data),
        error: error => console.error('[audio] decode failed', error),
      });
      this.decoder.configure({ codec: 'opus', sampleRate: packet.sampleRate, numberOfChannels: packet.channels });
      this.configured = key;
      this.nextTime = this.context.currentTime + 0.05;
    }
    this.decoder.decode(new EncodedAudioChunk({
      type: 'key',
      timestamp: packet.pts,
      data: packet.data,
    }));
  }

  private output(data: AudioData): void {
    const context = this.context;
    if (!context) { data.close(); return; }
    const buffer = context.createBuffer(data.numberOfChannels, data.numberOfFrames, data.sampleRate);
    for (let channel = 0; channel < data.numberOfChannels; channel += 1) {
      const plane = new Float32Array(data.numberOfFrames);
      data.copyTo(plane, { planeIndex: channel, format: 'f32-planar' });
      buffer.copyToChannel(plane, channel);
    }
    const source = context.createBufferSource();
    source.buffer = buffer;
    source.connect(context.destination);
    const startAt = Math.max(context.currentTime + 0.01, this.nextTime);
    source.start(startAt);
    this.nextTime = startAt + buffer.duration;
    data.close();
  }

  async close(): Promise<void> {
    this.decoder?.close();
    this.decoder = undefined;
    this.configured = '';
    if (this.context) await this.context.close();
    this.context = undefined;
    this.nextTime = 0;
  }
}
