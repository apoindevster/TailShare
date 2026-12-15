export interface Connection {
  port: number;
  read(): Promise<Uint8Array | null>;
  write(data: Uint8Array): Promise<void>;
  close(): void;
}
export const CHUNK = 64 * 1024;
export const MAX_JSON = 4 * 1024 * 1024;
const encoder = new TextEncoder();
const decoder = new TextDecoder("utf-8", { fatal: true });
// Only I/O failures are retryable. Invalid frames, failed verification, and
// destination write errors must never be mistaken for a broken connection.
export class ConnectionError extends Error {
  constructor(
    message = "The connection was interrupted.",
    options?: ErrorOptions,
  ) {
    super(message, options);
    this.name = "ConnectionError";
  }
}
export class LiveFileChanged extends Error {
  constructor() {
    super("The shared files changed. Refresh the file list and try again.");
  }
}
export function controlMessage(frame: {
  type: number;
  data: Uint8Array;
}): Record<string, unknown> {
  if (frame.type !== 1) throw new Error("Expected control message.");
  const value = JSON.parse(decoder.decode(frame.data));
  if (!value || typeof value !== "object" || Array.isArray(value))
    throw new Error("Invalid control message.");
  if (value.type === "error" && value.code === "changed")
    throw new LiveFileChanged();
  if (value.type === "error")
    throw new (value.code === "busy" ? ConnectionError : Error)(
      typeof value.message === "string"
        ? value.message.slice(0, 200)
        : "Peer rejected the request.",
    );
  return value;
}
export class Wire {
  private pending: Uint8Array = new Uint8Array();
  private offset = 0;
  // Only count payload bytes in the unfinished data frame. Control messages
  // and buffered bytes from the previous chunk cannot keep a stalled read alive.
  private partial: { at: number; bytes: number }[] = [];
  private cancellation = new AbortController();
  private writes: Promise<void> = Promise.resolve();
  constructor(readonly conn: Connection) {}
  private io<T>(action: () => Promise<T>): Promise<T> {
    const signal = this.cancellation.signal;
    if (signal.aborted) return Promise.reject(new ConnectionError());
    return new Promise<T>((resolve, reject) => {
      const cancelled = () => reject(new ConnectionError());
      signal.addEventListener("abort", cancelled, { once: true });
      Promise.resolve()
        .then(action)
        .then(resolve, (cause: unknown) => {
          reject(new ConnectionError(undefined, { cause }));
        })
        .finally(() => signal.removeEventListener("abort", cancelled));
    });
  }
  private recordFragment(bytes: number) {
    const at = performance.now();
    const last = this.partial.at(-1);
    if (last && Math.floor(at / 1000) === Math.floor(last.at / 1000)) {
      last.at = at;
      last.bytes += bytes;
    } else {
      this.partial.push({ at, bytes });
      // At most 16 one-second buckets intersect the rolling 15-second window.
      if (this.partial.length > 16) this.partial.shift();
    }
  }
  chunkAdvancing(now: number) {
    const last = this.partial.at(-1);
    if (!last || now - last.at > 5000) return false;
    let bytes = 0;
    for (const sample of this.partial)
      if (now - sample.at <= 15_000) bytes += sample.bytes;
    // A full chunk needs this pace to arrive within the two-minute deadline.
    return bytes >= CHUNK / 8;
  }
  private async exact(size: number, data = false): Promise<Uint8Array> {
    const result = new Uint8Array(size);
    let written = 0;
    while (written < size) {
      if (this.offset === this.pending.length) {
        const chunk = await this.io(() => this.conn.read());
        if (!chunk?.length)
          throw new ConnectionError(
            "Connection closed. Ask the sender to keep their tab open and reconnect.",
          );
        if (chunk.length > CHUNK) throw new Error("Oversized transport chunk.");
        this.pending = chunk;
        this.offset = 0;
      }
      const count = Math.min(size - written, this.pending.length - this.offset);
      result.set(
        this.pending.subarray(this.offset, this.offset + count),
        written,
      );
      written += count;
      this.offset += count;
      if (data && written < size) this.recordFragment(count);
    }
    if (data) this.partial.length = 0;
    return result;
  }
  async read(
    jsonLimit = MAX_JSON,
  ): Promise<{ type: number; data: Uint8Array }> {
    const header = await this.exact(5);
    const type = header[0];
    const size = new DataView(header.buffer).getUint32(1);
    if (
      (type !== 1 && type !== 2) ||
      size === 0 ||
      size > (type === 1 ? jsonLimit : CHUNK)
    )
      throw new Error("Invalid or oversized protocol frame.");
    return { type, data: await this.exact(size, type === 2) };
  }
  async json(limit = MAX_JSON): Promise<Record<string, unknown>> {
    return controlMessage(await this.read(limit));
  }
  send(type: number, data: Uint8Array): Promise<void> {
    // A live policy update can be sent during a file or manifest write. Keep
    // every complete frame together, including JSON frames split across writes.
    // A failed write poisons the stream: never append to a torn frame.
    this.writes = this.writes.then(() => this.writeFrame(type, data));
    void this.writes.catch(() => {});
    return this.writes;
  }
  private async writeFrame(type: number, data: Uint8Array) {
    if (!data.length || data.length > (type === 1 ? MAX_JSON : CHUNK))
      throw new Error("Frame exceeds protocol limit.");
    const header = new Uint8Array(5);
    header[0] = type;
    new DataView(header.buffer).setUint32(1, data.length);
    if (data.length <= CHUNK) {
      // Keep the tiny header with its payload across the worker/TCP boundary.
      // Separate awaited writes add a worker round trip and can flush a tiny
      // TCP segment before the payload is available. Wire format is unchanged.
      const frame = new Uint8Array(header.length + data.length);
      frame.set(header);
      frame.set(data, header.length);
      await this.io(() => this.conn.write(frame));
      return;
    }
    await this.io(() => this.conn.write(header));
    for (let i = 0; i < data.length; i += CHUNK)
      await this.io(() => this.conn.write(data.subarray(i, i + CHUNK)));
  }
  sendJSON(value: unknown) {
    return this.send(1, encoder.encode(JSON.stringify(value)));
  }
  close() {
    this.cancellation.abort();
    this.conn.close();
  }
}
