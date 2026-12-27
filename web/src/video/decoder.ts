import type { VideoPacket } from '../transport/types';
import { parseH264AccessUnit } from './h264';

export type DecoderStatus = (message: string) => void;

export class H264CanvasDecoder {
  private readonly context: CanvasRenderingContext2D;
  private readonly backdropContext?: CanvasRenderingContext2D;
  private decoder?: VideoDecoder;
  private sps?: Uint8Array;
  private pps?: Uint8Array;
  private codec = 'avc1.42E01E';
  private description?: Uint8Array;
  private waitingForKeyFrame = true;
  private lastTimestamp = -1;
  private disposed = false;
  private frameRendered = false;
  private frameWidth = 0;
  private frameHeight = 0;

  constructor(
    private readonly canvas: HTMLCanvasElement,
    private readonly onStatus: DecoderStatus = () => undefined,
    private readonly backdropCanvas?: HTMLCanvasElement,
    private readonly onFrameSize: (width: number, height: number) => void = () => undefined,
  ) {
    const context = canvas.getContext('2d', { alpha: false, desynchronized: true });
    if (!context) throw new Error('Canvas 2D is unavailable');
    this.context = context;
    this.backdropContext = backdropCanvas?.getContext('2d', { alpha: false, desynchronized: true }) ?? undefined;
  }

  push(packet: VideoPacket): void {
    if (this.disposed) return;

    let parsed;
    try {
      parsed = parseH264AccessUnit(packet.data, this.sps, this.pps);
    } catch (error) {
      this.onStatus(error instanceof Error ? error.message : 'Invalid H.264 data');
      return;
    }

    if (parsed.sps) this.sps = parsed.sps;
    if (parsed.pps) this.pps = parsed.pps;

    // Scrcpy sends codec configuration (SPS/PPS) as a dedicated packet.
    // Cache it for VideoDecoder.configure(), but do not submit an empty chunk.
    if (parsed.data.length === 0) {
      this.onStatus(this.sps && this.pps ? 'H.264 参数已就绪，等待关键帧' : '等待 H.264 SPS/PPS');
      return;
    }

    if (parsed.description && (
      !this.description ||
      !this.sameBytes(this.description, parsed.description)
    )) {
      this.codec = parsed.codec;
      this.description = parsed.description;
      this.resetDecoder();
    }

    if (!this.decoder || this.decoder.state === 'closed') {
      if (!this.sps || !this.pps || !this.description) {
        this.onStatus('等待 H.264 SPS/PPS');
        return;
      }
      try {
        this.configure();
      } catch (error) {
        this.onStatus(error instanceof Error ? error.message : '视频解码器初始化失败');
        return;
      }
    }

    if (this.waitingForKeyFrame && !parsed.keyFrame && !packet.keyFrame) return;

    const decoder = this.decoder;
    if (!decoder || decoder.state !== 'configured') return;

    // Avoid unbounded latency. After a reset, resume at the next IDR frame.
    if (decoder.decodeQueueSize > 10) {
      this.resetDecoder();
      this.waitingForKeyFrame = true;
      this.onStatus('视频解码积压，等待关键帧恢复');
      return;
    }

    const keyFrame = parsed.keyFrame || packet.keyFrame;
    if (this.waitingForKeyFrame && !keyFrame) return;

    const timestamp = Number.isFinite(packet.pts) && packet.pts > this.lastTimestamp
      ? packet.pts
      : Math.max(this.lastTimestamp + 1, Math.round(performance.now() * 1000));
    this.lastTimestamp = Math.max(this.lastTimestamp, timestamp);

    try {
      const data = parsed.data.slice().buffer as ArrayBuffer;
      decoder.decode(new EncodedVideoChunk({
        type: keyFrame ? 'key' : 'delta',
        timestamp,
        data,
      }));
      if (keyFrame) {
        this.waitingForKeyFrame = false;
      }
    } catch (error) {
      this.resetDecoder();
      this.waitingForKeyFrame = true;
      this.onStatus(error instanceof Error ? error.message : '视频解码失败');
    }
  }

  private configure(): void {
    if (!('VideoDecoder' in window)) {
      throw new Error('当前浏览器不支持 WebCodecs VideoDecoder');
    }

    this.decoder = new VideoDecoder({
      output: frame => this.draw(frame),
      error: error => {
        this.onStatus(`视频解码器错误：${error.message}`);
        this.waitingForKeyFrame = true;
      },
    });

    this.decoder.configure({
      codec: this.codec,
      description: this.description!.slice().buffer as ArrayBuffer,
      optimizeForLatency: true,
      hardwareAcceleration: 'prefer-hardware',
    });
    this.waitingForKeyFrame = true;
    this.onStatus('解码器已初始化，等待关键帧');
  }

  private resetDecoder(): void {
    if (this.decoder && this.decoder.state !== 'closed') {
      this.decoder.close();
    }
    this.decoder = undefined;
    this.waitingForKeyFrame = true;
  }

  private draw(frame: VideoFrame): void {
    try {
      const width = frame.displayWidth || frame.codedWidth;
      const height = frame.displayHeight || frame.codedHeight;
      if (width <= 0 || height <= 0) return;

      if (this.canvas.width !== width || this.canvas.height !== height) {
        this.canvas.width = width;
        this.canvas.height = height;
      }

      this.context.fillStyle = '#000';
      this.context.fillRect(0, 0, width, height);
      this.context.drawImage(frame, 0, 0, width, height);
      if (this.backdropCanvas) {
        if (this.backdropCanvas.width !== width || this.backdropCanvas.height !== height) {
          this.backdropCanvas.width = width;
          this.backdropCanvas.height = height;
        }
        this.backdropContext?.drawImage(frame, 0, 0, width, height);
      }
      if (this.frameWidth !== width || this.frameHeight !== height) {
        this.frameWidth = width;
        this.frameHeight = height;
        this.onFrameSize(width, height);
      }
      if (!this.frameRendered) {
        this.frameRendered = true;
        this.onStatus('视频已连接');
      }
    } finally {
      frame.close();
    }
  }

  private sameBytes(a: Uint8Array, b: Uint8Array): boolean {
    if (a.length !== b.length) return false;
    for (let i = 0; i < a.length; i += 1) {
      if (a[i] !== b[i]) return false;
    }
    return true;
  }

  // Reset all stream-specific decoder state when a new WebSocket
  // subscription is established. The next replayed SPS/PPS + IDR initializes
  // a clean decoder without requiring a page reload or Scrcpy restart.
  resetStream(): void {
    if (this.disposed) return;
    this.resetDecoder();
    this.sps = undefined;
    this.pps = undefined;
    this.description = undefined;
    this.codec = 'avc1.42E01E';
    this.lastTimestamp = -1;
    this.frameRendered = false;
  }

  close(): void {
    this.disposed = true;
    this.resetDecoder();
  }
}
