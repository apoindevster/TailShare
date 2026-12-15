import { ConnectionError, controlMessage, Wire } from "./wire";

type Frame = { type: number; data: Uint8Array };

// Listen for policy changes while idle or saving a chunk. Keep at most one
// non-policy frame ahead of the consumer, preserving file/ZIP backpressure.
export class ControlInbox {
  private buffered?: Frame;
  private advance?: () => void;
  private waiting?: {
    resolve: (frame: Frame) => void;
    reject: (error: Error) => void;
  };
  private failure?: Error;

  constructor(
    private wire: Wire,
    private control: (message: Record<string, unknown>) => boolean,
  ) {
    void this.pump().catch((error: unknown) =>
      this.fail(
        error instanceof Error ? error : new Error("Invalid peer response."),
      ),
    );
  }
  private async pump() {
    while (!this.failure) {
      const frame = await this.wire.read(4096);
      if (this.failure) return;
      if (frame.type === 1 && this.control(controlMessage(frame))) continue;
      if (this.waiting) {
        const reader = this.waiting;
        this.waiting = undefined;
        reader.resolve(frame);
      } else {
        this.buffered = frame;
        await new Promise<void>((resolve) => {
          this.advance = resolve;
        });
      }
    }
  }
  private fail(error: Error) {
    if (this.failure) return;
    this.failure = error;
    this.buffered = undefined;
    this.waiting?.reject(error);
    this.waiting = undefined;
    this.advance?.();
    this.advance = undefined;
    this.wire.close();
  }
  read(_limit = 4096): Promise<Frame> {
    if (this.failure) return Promise.reject(this.failure);
    if (this.buffered) {
      const frame = this.buffered;
      this.buffered = undefined;
      this.advance?.();
      this.advance = undefined;
      return Promise.resolve(frame);
    }
    if (this.waiting)
      return Promise.reject(
        new Error("Concurrent protocol reads are not supported."),
      );
    return new Promise((resolve, reject) => {
      this.waiting = { resolve, reject };
    });
  }
  async json(_limit = 4096) {
    return controlMessage(await this.read());
  }
  throwIfInvalid() {
    // A rejected policy can close the wire before the consumer's next write.
    // Preserve that terminal protocol error rather than treating it as an outage.
    if (this.failure && !(this.failure instanceof ConnectionError))
      throw this.failure;
  }
  close() {
    this.fail(new ConnectionError());
  }
}
