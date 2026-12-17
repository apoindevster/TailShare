import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";
import {
  type Entry,
  type Invite,
  type LocalShare,
  type Manifest,
  type SharePolicy,
  MAX_SHARE_USES,
  hasExpired,
  shareToken,
  validateManifest,
} from "./model";
import {
  CHUNK,
  ConnectionError,
  LiveFileChanged,
  controlMessage,
  Wire,
  type Connection,
} from "./wire";
import { PORT, tailcat, type Listener, type Transport } from "./transport";
import { ControlInbox } from "./control-inbox";

export const MAX_RESUME_VISITS = 64;
const RETRY_DELAYS = [1000, 2000, 5000, 15_000, 30_000, 60_000];
export const EXPIRY_REFRESH_GRACE = 45_000;
const MAX_EXPIRY_AHEAD = 24 * 60 * 60_000;
function validExpiry(value: unknown): value is number | null {
  return (
    value === null ||
    (typeof value === "number" &&
      Number.isSafeInteger(value) &&
      value > Date.now() &&
      value <= 8.64e15)
  );
}
function isExtension(previous: number | null, next: number | null) {
  return (
    previous === next ||
    (previous !== null && (next === null || next > previous))
  );
}
type ExpiryPeer = {
  announced: number | null;
  ready: boolean;
  sending: boolean;
};
const isToken = (value: unknown): value is string =>
  typeof value === "string" && /^[a-f0-9]{64}$/.test(value);
type Visit = {
  recipient: number;
  conn?: Connection;
};
// Only these fixed, intentional messages may cross the authenticated channel.
class ShareError extends Error {}
class BusyShareError extends ShareError {}
async function readSource(file: File, offset: number, end: number) {
  try {
    const bytes = new Uint8Array(await file.slice(offset, end).arrayBuffer());
    if (bytes.length !== end - offset) throw new Error("Incomplete read");
    return bytes;
  } catch {
    throw new ShareError(
      "The selected file is no longer readable. Ask the sender to choose it again.",
    );
  }
}

function equalToken(a: unknown, b: string) {
  if (typeof a !== "string" || a.length !== b.length) return false;
  let mismatch = 0;
  for (let i = 0; i < b.length; i++)
    mismatch |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return mismatch === 0;
}
export type HostEvent =
  | { type: "peers"; count: number }
  | { type: "sent"; name: string; bytes: number }
  | { type: "upload"; transfer: HostTransfer }
  | { type: "uses"; count: number; limit: number | null }
  | { type: "expiry"; expiresAt: number | null; legacyRecipients: number }
  | { type: "expired"; reason: "time" | "uses" };
export type HostTransfer = {
  id: number;
  recipient: number;
  entry: Entry;
  bytes: number;
  /** Bytes already received before this attempt; excluded from Data sent. */
  resumedFrom?: number;
  total: number;
  state: "sending" | "sent" | "interrupted";
};
export class ShareHost {
  readonly token = shareToken();
  private deadline: number | null;
  readonly maxUses: number | null;
  private listener?: Listener;
  private connections = new Map<Connection, Wire>();
  private transfers = new Map<Connection, HostTransfer>();
  private transferID = 0;
  private peers = new Set<Connection>();
  private visits = new Map<string, Visit>();
  private expiryPeers = new Map<Connection, ExpiryPeer>();
  private uses = 0;
  private stopped = false;
  private timer?: ReturnType<typeof setTimeout>;
  constructor(
    readonly share: LocalShare,
    policy: SharePolicy = { minutes: 60, maxUses: null },
    private event: (event: HostEvent) => void = () => {},
    private transport: Transport = tailcat,
  ) {
    const { minutes, maxUses } = policy;
    if (
      minutes !== null &&
      (!Number.isSafeInteger(minutes) || minutes < 1 || minutes > 1440)
    )
      throw new Error(
        "Choose an expiry between 1 minute and 24 hours, or Never.",
      );
    if (
      maxUses !== null &&
      (!Number.isSafeInteger(maxUses) ||
        maxUses < 1 ||
        maxUses > MAX_SHARE_USES)
    )
      throw new Error(
        `Choose between 1 and ${MAX_SHARE_USES} recipient connections.`,
      );
    this.deadline = minutes === null ? null : Date.now() + minutes * 60_000;
    this.maxUses = maxUses;
    validateManifest({
      version: 1,
      entries: share.entries,
      expiresAt: this.expiresAt,
    });
  }
  get expiresAt() {
    return this.deadline;
  }
  extend(minutes: number | null) {
    if (!this.listener || this.ended)
      throw new Error(
        "This share has ended. Create a new link to share again.",
      );
    if (this.deadline === null)
      throw new Error("This share already has no time limit.");
    if (
      minutes !== null &&
      (!Number.isSafeInteger(minutes) || minutes < 1 || minutes > 1440)
    )
      throw new Error(
        "Choose an extension between 1 minute and 24 hours, or Never.",
      );
    const next = minutes === null ? null : this.deadline + minutes * 60_000;
    if (next !== null && next - Date.now() > MAX_EXPIRY_AHEAD)
      throw new Error("Keep expiry within 24 hours from now, or choose Never.");
    this.deadline = next;
    this.armExpiry();
    for (const conn of this.expiryPeers.keys()) this.announceExpiry(conn);
    this.event({
      type: "expiry",
      expiresAt: next,
      legacyRecipients: [...this.peers].filter(
        (conn) => !this.expiryPeers.has(conn),
      ).length,
    });
    return next;
  }
  private armExpiry() {
    clearTimeout(this.timer);
    if (this.deadline !== null && !this.stopped)
      this.timer = setTimeout(
        () => {
          // A stale queued timer must not revoke a newly extended share.
          if (hasExpired(this.deadline)) this.expire("time");
          else this.armExpiry();
        },
        Math.max(0, this.deadline - Date.now()),
      );
  }
  private announceExpiry(conn: Connection) {
    const peer = this.expiryPeers.get(conn),
      wire = this.connections.get(conn);
    if (
      !peer ||
      !wire ||
      !peer.ready ||
      peer.sending ||
      this.ended ||
      peer.announced === this.deadline
    )
      return;
    peer.sending = true;
    // Coalesce repeated clicks: one policy write per peer may be pending, plus
    // the latest deadline. Wire serializes it with the file/manifest frames.
    const expiresAt = this.deadline;
    void wire
      .sendJSON({ type: "expiry", expiresAt })
      .then(() => {
        peer.announced = expiresAt;
        peer.sending = false;
        this.announceExpiry(conn);
      })
      .catch(() => wire.close());
  }
  async start(): Promise<Invite> {
    const listener = await this.transport.listen((conn) => {
      void this.serve(conn);
    });
    if (this.ended) {
      listener.close();
      throw new Error("Sharing was stopped.");
    }
    this.listener = listener;
    this.armExpiry();
    return { address: listener.addr, token: this.token };
  }
  stop() {
    if (this.stopped) return;
    this.stopped = true;
    clearTimeout(this.timer);
    this.visits.clear();
    this.expiryPeers.clear();
    for (const [conn, transfer] of this.transfers)
      this.report(conn, { ...transfer, state: "interrupted" });
    this.listener?.close();
    for (const wire of this.connections.values()) wire.close();
    this.connections.clear();
  }
  private report(conn: Connection, transfer: HostTransfer) {
    if (transfer.state === "sending") this.transfers.set(conn, transfer);
    else this.transfers.delete(conn);
    this.event({ type: "upload", transfer });
  }
  private get ended() {
    return this.stopped || hasExpired(this.expiresAt);
  }
  private get exhausted() {
    return this.maxUses !== null && this.uses >= this.maxUses;
  }
  private expire(reason: "time" | "uses") {
    if (this.stopped) return;
    this.stop();
    this.event({ type: "expired", reason });
  }
  private releaseVisit(token: string) {
    this.visits.delete(token);
    this.finishIfExhausted();
  }
  private finishIfExhausted() {
    if (this.exhausted && this.peers.size === 0 && this.visits.size === 0)
      this.expire("uses");
  }
  private async serve(conn: Connection) {
    if (
      this.ended ||
      conn.port !== PORT ||
      // Four admitted recipients plus a bounded set of pending handshakes.
      // A reconnect may replace a connection that has not noticed its loss yet.
      this.connections.size >= 8
    ) {
      conn.close();
      return;
    }
    const wire = new Wire(conn);
    this.connections.set(conn, wire);
    let authenticated = false;
    let resumeToken: string | undefined;
    let visit: Visit | undefined;
    let departed = false;
    const authTimer = setTimeout(() => wire.close(), 10_000);
    const ensureLive = () => {
      if (this.ended || (visit && visit.conn !== conn))
        throw new ShareError("This share or connection has ended.");
    };
    try {
      const hello = await wire.json(4096);
      if (
        hello.type !== "hello" ||
        hello.version !== 1 ||
        !equalToken(hello.token, this.token)
      )
        throw new Error("Invalid share credentials.");
      authenticated = true;
      if (this.ended) throw new ShareError("This share has expired.");
      // Reserve or rejoin a visit without yielding. A ticket can only be used
      // with the original share secret and never grants access after expiry.
      if (typeof hello.resume === "string") {
        resumeToken = hello.resume;
        visit = isToken(resumeToken) ? this.visits.get(resumeToken) : undefined;
        if (!visit)
          throw new ShareError(
            "This recipient session has ended. Ask the sender for a new share.",
          );
        if (!visit.conn && this.peers.size >= 4)
          throw new BusyShareError(
            "The sender is busy with four recipients. Waiting for a free connection.",
          );
        if (visit.conn) {
          this.peers.delete(visit.conn);
          this.connections.get(visit.conn)?.close();
        }
        visit.conn = conn;
      } else {
        if (this.exhausted)
          throw new ShareError("All uses of this share have been consumed.");
        if (this.peers.size >= 4)
          throw new ShareError(
            "The sender is serving four recipients. Try again shortly.",
          );
        // Keep paused visits for the share's lifetime. Never evict a recipient
        // that may be waiting through a long outage. Bound retained credentials.
        if (hello.resume === true) {
          if (this.visits.size >= MAX_RESUME_VISITS)
            throw new ShareError(
              "The sender has too many paused recipient sessions. Ask them to start a new share.",
            );
          resumeToken = shareToken();
          visit = { recipient: this.uses + 1, conn };
          this.visits.set(resumeToken, visit);
        }
        this.uses++;
        this.event({ type: "uses", count: this.uses, limit: this.maxUses });
      }
      clearTimeout(authTimer);
      // Local ordinal only: no peer address, key, or claimed identity is exposed.
      const recipient = visit?.recipient ?? this.uses;
      this.peers.add(conn);
      if (hello.expiryUpdates === true)
        this.expiryPeers.set(conn, {
          announced: this.deadline,
          ready: false,
          sending: false,
        });
      this.event({ type: "peers", count: this.peers.size });
      await wire.sendJSON({
        type: "manifest",
        version: 1,
        entries: this.share.entries,
        expiresAt: this.expiresAt,
        ...(resumeToken ? { resumeToken } : {}),
        ...(hello.expiryUpdates === true ? { expiryUpdates: true } : {}),
      });
      const expiryPeer = this.expiryPeers.get(conn);
      if (expiryPeer) {
        expiryPeer.ready = true;
        this.announceExpiry(conn);
      }
      while (!this.ended) {
        const request = await wire.json(4096);
        ensureLive();
        if (request.type === "bye") {
          departed = true;
          await wire.sendJSON({ type: "bye" });
          break;
        }
        if (request.type !== "get" || typeof request.id !== "string")
          throw new ShareError("Invalid file request.");
        const file = this.share.files.get(request.id);
        const entry = this.share.entries.find(
          (e) => e.id === request.id && e.kind === "file",
        );
        if (!file || !entry)
          throw new ShareError("This file is not part of the share.");
        if (file.size !== entry.size)
          throw new ShareError(
            "The selected file changed. Ask the sender to choose it again.",
          );
        const resumedFrom = request.offset ?? 0;
        if (
          typeof resumedFrom !== "number" ||
          !Number.isSafeInteger(resumedFrom) ||
          resumedFrom < 0 ||
          resumedFrom > entry.size ||
          (resumedFrom !== entry.size && resumedFrom % CHUNK !== 0) ||
          (resumedFrom > 0 && (!visit || !isToken(request.prefixSha256)))
        )
          throw new ShareError("Invalid resume offset or verification digest.");
        const hash = sha256.create();
        let heartbeat = 0;
        // Re-read and verify the prefix before sending more data. No prefix
        // bytes are retransmitted or buffered, and changed files fail closed.
        for (let offset = 0; offset < resumedFrom; offset += CHUNK) {
          ensureLive();
          if (Date.now() - heartbeat >= 1000) {
            await wire.sendJSON({
              type: "checking",
              id: entry.id,
              offset: resumedFrom,
            });
            heartbeat = Date.now();
          }
          const bytes = await readSource(
            file,
            offset,
            Math.min(offset + CHUNK, resumedFrom),
          );
          ensureLive();
          hash.update(bytes);
        }
        if (
          resumedFrom &&
          bytesToHex(hash.clone().digest()) !== request.prefixSha256
        )
          throw new ShareError(
            "The shared file changed. Download discarded; ask the sender to share it again.",
          );
        let transfer: HostTransfer = {
          id: ++this.transferID,
          recipient,
          entry,
          bytes: resumedFrom,
          ...(resumedFrom ? { resumedFrom } : {}),
          total: entry.size,
          state: "sending",
        };
        this.report(conn, transfer);
        await wire.sendJSON({
          type: "start",
          id: entry.id,
          size: entry.size,
          ...(visit ? { offset: resumedFrom } : {}),
        });
        for (let offset = resumedFrom; offset < file.size; offset += CHUNK) {
          ensureLive();
          const bytes = await readSource(
            file,
            offset,
            Math.min(offset + CHUNK, file.size),
          );
          ensureLive();
          hash.update(bytes);
          await wire.send(2, bytes);
          ensureLive();
          // Await transport backpressure before counting bytes; this is not an
          // acknowledgement of recipient verification or a completed disk save.
          transfer = { ...transfer, bytes: transfer.bytes + bytes.length };
          this.report(conn, transfer);
        }
        ensureLive();
        await wire.sendJSON({
          type: "end",
          id: entry.id,
          sha256: bytesToHex(hash.digest()),
        });
        ensureLive();
        this.report(conn, { ...transfer, state: "sent" });
        this.event({ type: "sent", name: entry.path, bytes: entry.size });
      }
    } catch (error) {
      // No metadata or internal errors are disclosed before authentication.
      if (authenticated && error instanceof ShareError) {
        // These errors occur between whole frames, never after a failed write.
        const timeout = setTimeout(() => wire.close(), 1000);
        await wire
          .sendJSON({
            type: "error",
            message: error.message,
            ...(error instanceof BusyShareError ? { code: "busy" } : {}),
          })
          .catch(() => {});
        clearTimeout(timeout);
      }
    } finally {
      clearTimeout(authTimer);
      const transfer = this.transfers.get(conn);
      if (transfer) this.report(conn, { ...transfer, state: "interrupted" });
      wire.close();
      this.connections.delete(conn);
      this.expiryPeers.delete(conn);
      if (this.peers.delete(conn))
        this.event({ type: "peers", count: this.peers.size });
      if (visit?.conn === conn && resumeToken && !this.stopped) {
        visit.conn = undefined;
        if (departed) this.releaseVisit(resumeToken);
      }
      this.finishIfExhausted();
    }
  }
}
export interface Sink {
  write(bytes: Uint8Array): Promise<void>;
  close(): Promise<void>;
  abort(): Promise<void>;
}
export type Progress = {
  entry: Entry;
  bytes: number;
  total: number;
  recovery?: {
    attempt: number;
    phase: "reconnecting" | "waiting" | "checking";
  };
};

// A deadline/cancel must settle even when an underlying worker call is stalled.
// Late dial results are closed by open(), so cancelling never leaks a connection.
function bounded<T>(
  task: Promise<T>,
  milliseconds: number,
  signal: AbortSignal,
): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const cancel = () => {
      cleanup();
      reject(new Error("Download cancelled."));
    };
    const timer = setTimeout(() => {
      signal.removeEventListener("abort", cancel);
      reject(new ConnectionError("The sender did not respond in time."));
    }, milliseconds);
    const cleanup = () => {
      clearTimeout(timer);
      signal.removeEventListener("abort", cancel);
    };
    signal.addEventListener("abort", cancel, { once: true });
    if (signal.aborted) {
      cleanup();
      cancel();
    }
    task.then(
      (value) => {
        cleanup();
        resolve(value);
      },
      (error: unknown) => {
        cleanup();
        reject(error);
      },
    );
  });
}

export class ShareClient {
  private wire?: Wire;
  private inbox?: ControlInbox;
  private expiryUpdates = false;
  private liveFiles = false;
  private retime?: () => void;
  private renewed?: () => void;
  private busy = false;
  private stopped = false;
  private invite?: Invite;
  private resumeToken?: string;
  private cancellation = new AbortController();
  private wakeRetry?: () => void;
  manifest?: Manifest;
  constructor(
    private transport: Transport = tailcat,
    private onExpiry: (expiresAt: number | null) => void = () => {},
  ) {}
  async connect(invite: Invite) {
    this.invite = { ...invite };
    try {
      await this.open(false);
      return this.manifest!;
    } catch (error) {
      this.close();
      throw error;
    }
  }
  get canRefresh() {
    return this.liveFiles && !!this.resumeToken && !this.stopped;
  }
  // Only explicit refresh can replace the approved manifest. A transfer
  // reconnect must still verify its original file set and saved prefix.
  async refresh() {
    if (!this.canRefresh || this.busy || this.timeLeft === 0)
      throw new Error("Cannot refresh this share.");
    this.busy = true;
    try {
      await this.open(true, true);
      return this.manifest!;
    } finally {
      this.busy = false;
    }
  }
  private async open(resuming: boolean, refresh = false) {
    const invite = this.invite;
    if (!invite || this.stopped) throw new Error("Connection cancelled.");
    this.inbox?.close();
    this.inbox = undefined;
    this.wire?.close();
    let finished = false;
    let wire: Wire | undefined;
    let successful = false;
    const task = (async () => {
      let conn: Connection;
      try {
        conn = await this.transport.dial(invite.address);
      } catch (cause) {
        throw new ConnectionError(undefined, { cause });
      }
      if (finished || this.stopped) {
        conn.close();
        throw new Error("Connection cancelled.");
      }
      wire = new Wire(conn);
      this.wire = wire;
      await wire.sendJSON({
        type: "hello",
        version: 1,
        token: invite.token,
        resume: resuming ? this.resumeToken : true,
        expiryUpdates: true,
      });
      const message = await wire.json();
      if (message.type !== "manifest")
        throw new Error("Unexpected share response.");
      const manifest = validateManifest(message);
      const expiryUpdates = message.expiryUpdates === true;
      if (
        resuming &&
        (message.resumeToken !== this.resumeToken ||
          manifest.version !== this.manifest!.version ||
          (message.liveFiles === true) !== this.liveFiles ||
          (manifest.expiresAt !== this.manifest!.expiresAt &&
            !(
              this.expiryUpdates &&
              expiryUpdates &&
              isExtension(this.manifest!.expiresAt, manifest.expiresAt)
            )))
      )
        throw new Error(
          "The share changed while reconnecting. Download discarded.",
        );
      if (
        resuming &&
        !refresh &&
        JSON.stringify(manifest.entries) !==
          JSON.stringify(this.manifest!.entries)
      ) {
        if (this.liveFiles) throw new LiveFileChanged();
        throw new Error(
          "The share changed while reconnecting. Download discarded.",
        );
      }
      if (message.resumeToken !== undefined && !isToken(message.resumeToken))
        throw new Error("Invalid reconnect credentials.");
      this.resumeToken = message.resumeToken as string | undefined;
      const previous = this.manifest?.expiresAt;
      this.manifest = manifest;
      this.liveFiles = message.liveFiles === true;
      this.expiryUpdates = expiryUpdates;
      if (expiryUpdates)
        this.inbox = new ControlInbox(wire, (control) => {
          if (control.type !== "expiry") return false;
          const next = control.expiresAt;
          if (
            !validExpiry(next) ||
            !isExtension(this.manifest!.expiresAt, next)
          )
            throw new Error(
              "Invalid share expiry update. Reconnect before downloading.",
            );
          this.manifest = { ...this.manifest!, expiresAt: next };
          this.retime?.();
          this.renewed?.();
          this.onExpiry(next);
          return true;
        });
      if (previous !== undefined && previous !== manifest.expiresAt)
        this.onExpiry(manifest.expiresAt);
    })();
    try {
      await bounded(
        task,
        Math.min(resuming ? 45_000 : 120_000, this.timeLeft),
        this.cancellation.signal,
      );
      successful = true;
    } finally {
      finished = true;
      if (!successful) wire?.close();
    }
  }
  get closed() {
    return this.stopped;
  }
  close() {
    this.stopped = true;
    this.cancellation.abort();
    this.inbox?.close();
    this.wire?.close();
    this.invite = undefined;
    this.resumeToken = undefined;
  }
  async disconnect() {
    if (!this.wire || this.stopped || this.busy) {
      this.close();
      return;
    }
    this.stopped = true;
    // A graceful departure revokes its reconnect ticket immediately.
    const timer = setTimeout(() => this.wire?.close(), 1500);
    try {
      await this.wire.sendJSON({ type: "bye" });
      await (this.inbox ?? this.wire).json(4096);
    } catch {
      // Local cleanup still wins when the sender is offline.
    } finally {
      clearTimeout(timer);
      this.close();
    }
  }
  private get timeLeft() {
    const expiresAt = this.manifest?.expiresAt;
    // A bounded refresh window permits a delayed extension to arrive. The
    // sender still enforces its deadline, and saving requires explicit renewal.
    return expiresAt == null
      ? Infinity
      : Math.max(
          0,
          expiresAt +
            (this.expiryUpdates ? EXPIRY_REFRESH_GRACE : 0) -
            Date.now(),
        );
  }
  retryNow() {
    this.wakeRetry?.();
  }
  private async confirmExpiry() {
    if (!hasExpired(this.manifest!.expiresAt)) return;
    // The last data/end frames can precede a policy update in the same stream.
    // Give the inbox a chance to read it before reopening the connection.
    try {
      await bounded(
        new Promise<void>((resolve) => {
          this.renewed = resolve;
        }),
        Math.min(5000, this.timeLeft),
        this.cancellation.signal,
      );
    } finally {
      this.renewed = undefined;
    }
  }
  private async retryDelay(milliseconds: number) {
    const signal = this.cancellation.signal;
    if (signal.aborted) throw new Error("Download cancelled.");
    await new Promise<void>((resolve, reject) => {
      const cleanup = () => {
        clearTimeout(timer);
        signal.removeEventListener("abort", cancel);
        this.wakeRetry = undefined;
      };
      const cancel = () => {
        cleanup();
        reject(new Error("Download cancelled."));
      };
      const ready = () => {
        cleanup();
        resolve();
      };
      const timer = setTimeout(ready, Math.min(milliseconds, this.timeLeft));
      this.wakeRetry = ready;
      signal.addEventListener("abort", cancel, { once: true });
    });
  }

  async receive(
    entry: Entry,
    sink: Sink,
    onProgress: (p: Progress) => void = () => {},
  ) {
    const selected = this.manifest?.entries.find(
      (e) => e.id === entry.id && e.kind === "file",
    );
    if (
      !this.wire ||
      this.stopped ||
      this.busy ||
      !selected ||
      JSON.stringify(selected) !== JSON.stringify(entry) ||
      this.timeLeft === 0
    ) {
      await sink.abort().catch(() => {});
      throw new Error("Reconnect before downloading.");
    }
    this.busy = true;
    const hash = sha256.create();
    let bytes = 0;
    let retries = 0;
    let reconnect = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let idleUntil = 0;
    let checkAt = 0;
    let earlyRetryOffset = -1;
    let saving = false;
    const arm = () => {
      clearTimeout(timer);
      const wire = this.wire;
      if (saving || !wire) return;
      timer = setTimeout(
        () => {
          const now = performance.now();
          if (checkAt < idleUntil && now < idleUntil && this.timeLeft > 0) {
            if (wire.chunkAdvancing(now)) {
              checkAt = Math.min(now + 5000, idleUntil);
              arm();
              return;
            }
            // Give the replacement stream the full deadline at this offset.
            // A slow link must not keep losing the same partial chunk.
            earlyRetryOffset = bytes;
          }
          wire.close();
        },
        Math.max(
          0,
          Math.ceil(Math.min(checkAt - performance.now(), this.timeLeft)),
        ),
      );
    };
    const touch = (phase: "request" | "data" | "control" = "control") => {
      const now = performance.now();
      idleUntil = now + (phase === "request" ? 15_000 : 120_000);
      checkAt =
        phase === "data" && this.resumeToken && bytes !== earlyRetryOffset
          ? now + 30_000
          : idleUntil;
      arm();
    };
    this.retime = arm;
    const ensureLive = () => {
      if (this.stopped) throw new Error("Download cancelled.");
      if (this.timeLeft === 0)
        throw new Error(
          "This share expired. Download discarded; ask the sender for a new share.",
        );
    };
    const report = (phase?: "reconnecting" | "waiting" | "checking") =>
      onProgress({
        entry,
        bytes,
        total: entry.size,
        ...(phase ? { recovery: { attempt: retries, phase } } : {}),
      });
    // Destination failures are never retried: a write may have partially
    // succeeded, so replaying it could corrupt a file or a streaming ZIP.
    const save = async (action: () => Promise<void>) => {
      clearTimeout(timer);
      saving = true;
      try {
        await action();
      } catch (cause) {
        throw new Error(
          "The browser could not save the download. Check free space and file permissions, then try again.",
          { cause },
        );
      } finally {
        saving = false;
      }
    };
    try {
      report();
      for (;;) {
        try {
          ensureLive();
          if (reconnect) await this.open(true);
          ensureLive();
          const wire = this.wire!;
          const reader = this.inbox ?? wire;
          touch("request");
          await wire.sendJSON({
            type: "get",
            id: entry.id,
            ...(this.resumeToken
              ? {
                  offset: bytes,
                  ...(bytes
                    ? { prefixSha256: bytesToHex(hash.clone().digest()) }
                    : {}),
                }
              : {}),
          });
          let start = await reader.json(4096);
          while (
            this.resumeToken &&
            bytes > 0 &&
            start.type === "checking" &&
            start.id === entry.id &&
            start.offset === bytes
          ) {
            ensureLive();
            report("checking");
            touch();
            start = await reader.json(4096);
          }
          if (
            start.type !== "start" ||
            start.id !== entry.id ||
            start.size !== entry.size ||
            (this.resumeToken && start.offset !== bytes)
          )
            throw new Error(
              "File metadata or resume offset changed. Download discarded.",
            );
          report();
          while (bytes < entry.size) {
            touch("data");
            const frame = await reader.read(4096);
            ensureLive();
            if (frame.type === 1) controlMessage(frame);
            if (
              frame.type !== 2 ||
              bytes + frame.data.length > entry.size ||
              (bytes + frame.data.length < entry.size &&
                frame.data.length !== CHUNK &&
                this.resumeToken)
            )
              throw new Error("Invalid file length. Download discarded.");
            await save(() => sink.write(frame.data));
            ensureLive();
            // Commit the offset and hash only after the sink accepts the whole
            // chunk. A torn frame is discarded by Wire before reaching here.
            hash.update(frame.data);
            bytes += frame.data.length;
            report();
          }
          touch();
          const end = await reader.json(4096);
          if (
            end.type !== "end" ||
            end.id !== entry.id ||
            end.sha256 !== bytesToHex(hash.clone().digest())
          )
            throw new Error("File verification failed. Download discarded.");
          ensureLive();
          if (this.expiryUpdates) await this.confirmExpiry();
          if (hasExpired(this.manifest!.expiresAt))
            throw new ConnectionError(
              "Waiting for the sender to confirm the extended expiry.",
            );
          await save(() => sink.close());
          break;
        } catch (error) {
          clearTimeout(timer);
          ensureLive();
          if (!(error instanceof ConnectionError)) throw error;
          this.inbox?.throwIfInvalid();
          this.wire?.close();
          if (!this.resumeToken)
            throw new Error(
              "Connection interrupted. This sender does not support resuming; refresh both pages before starting a new share.",
              { cause: error },
            );
          retries++;
          report(retries <= 3 ? "reconnecting" : "waiting");
          await this.retryDelay(
            RETRY_DELAYS[Math.min(retries - 1, RETRY_DELAYS.length - 1)],
          );
          reconnect = true;
        }
      }
    } catch (error) {
      if (error instanceof LiveFileChanged && this.canRefresh) {
        this.inbox?.close();
        this.wire?.close();
      } else this.close();
      await sink.abort().catch(() => {});
      throw error;
    } finally {
      clearTimeout(timer);
      this.retime = undefined;
      this.busy = false;
      hash.destroy();
    }
  }
}
