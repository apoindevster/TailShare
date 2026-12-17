import { afterEach, describe, expect, it, vi } from "vitest";
import { File } from "node:buffer";
import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";
import { unzipSync } from "fflate";
import { createShare, type LocalShare } from "../src/lib/model";
import {
  ShareClient,
  ShareHost,
  EXPIRY_REFRESH_GRACE,
  MAX_RESUME_VISITS,
  type HostEvent,
  type Progress,
  type Sink,
} from "../src/lib/session";
import { CHUNK, Wire, type Connection } from "../src/lib/wire";
import type { Transport } from "../src/lib/transport";
import {
  downloadZip,
  DownloadCancelled,
  chooseSink,
} from "../src/lib/download";
import { uploadActivityReporter } from "../src/lib/upload-activity";
import { connectionPair } from "./helpers";

const file = (name: string, data: Uint8Array) =>
  new File([Buffer.from(data)], name, {
    lastModified: 1,
  }) as unknown as globalThis.File;
const body = new Uint8Array(CHUNK * 3 + 19).map((_, i) => i % 251);
const capture = () => {
  const chunks: Uint8Array[] = [];
  return {
    chunks,
    write: vi.fn(async (data: Uint8Array) => {
      chunks.push(data.slice());
    }),
    close: vi.fn(async () => {}),
    abort: vi.fn(async () => {
      chunks.length = 0;
    }),
  };
};
// Keep the protocol and both production endpoints intact; only sever transport
// writes/reads. Fragment headers and payloads as an actual stream may do.
function rig(
  options: {
    minutes?: number | null;
    maxUses?: number;
    share?: LocalShare;
    legacy?: boolean;
  } = {},
) {
  let incoming: ((conn: Connection) => void) | undefined;
  let serial = 0;
  const connections: Connection[] = [];
  const requests: Record<string, unknown>[] = [];
  const events: HostEvent[] = [];
  const network = {
    online: true,
    beforeWrite: async (
      _frame: Uint8Array,
      _connection: number,
      _conn: Connection,
    ): Promise<Uint8Array | void> => {},
  };
  const transport: Transport = {
    async listen(accept) {
      incoming = accept;
      return {
        addr: "synthetic",
        close() {
          incoming = undefined;
        },
      };
    },
    dial: vi.fn(async () => {
      if (!incoming || !network.online)
        throw new DOMException("The process was aborted", "AbortError");
      const [server, receiver] = connectionPair(1009);
      const id = ++serial;
      connections.push(server);
      incoming({
        ...server,
        async write(frame) {
          const remainder = await network.beforeWrite(frame, id, server);
          await server.write(remainder ?? frame);
        },
      });
      return {
        ...receiver,
        async write(frame: Uint8Array) {
          if (frame[0] === 1) {
            const message = JSON.parse(
              new TextDecoder().decode(frame.subarray(5)),
            );
            if (message.type === "hello" && options.legacy) {
              delete message.resume;
              delete message.expiryUpdates;
              return new Wire(receiver).sendJSON(message);
            }
            requests.push(message);
          }
          await receiver.write(frame);
        },
      };
    }),
  };
  const share =
    options.share ??
    createShare([
      file("first.bin", body),
      file("second.bin", body.slice(0, 79)),
      file("empty", new Uint8Array()),
    ]);
  const host = new ShareHost(
    share,
    { minutes: options.minutes ?? null, maxUses: options.maxUses ?? 1 },
    (e) => events.push(e),
    transport,
  );
  const client = new ShareClient(transport);
  return {
    transport,
    network,
    requests,
    events,
    connections,
    share,
    host,
    client,
    async start() {
      const invite = await host.start();
      const manifest = await client.connect(invite);
      return { invite, manifest };
    },
    stop() {
      client.close();
      host.stop();
    },
  };
}
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

async function settled<T>(task: Promise<T>) {
  let result: { value: T } | { error: unknown } | undefined;
  void task.then(
    (value) => {
      result = { value };
    },
    (error) => {
      result = { error };
    },
  );
  await vi.waitFor(() => expect(result).toBeDefined(), {
    timeout: 20_000,
    interval: 20,
  });
  if ("error" in result!) throw result.error;
  return result!.value;
}

describe("browser transfer recovery", () => {
  it.each(["torn frame", "end frame", "empty end"])(
    "resumes a lost %s, verifies once, and preserves a one-use visit",
    async (failure) => {
      vi.useFakeTimers();
      const r = rig();
      let writes = 0;
      r.network.beforeWrite = async (frame, connection, conn) => {
        if (connection !== 1) return;
        const control =
          frame[0] === 1
            ? JSON.parse(new TextDecoder().decode(frame.subarray(5)))
            : undefined;
        if (
          (failure === "torn frame" && frame[0] === 2 && ++writes === 2) ||
          (failure !== "torn frame" && control?.type === "end")
        ) {
          await conn.write(frame.subarray(0, 11));
          conn.close();
          throw new Error("connection lost");
        }
      };
      try {
        const { manifest } = await r.start();
        const entry = manifest.entries[failure === "empty end" ? 2 : 0];
        const out = capture();
        const progress: Progress[] = [];
        await settled(r.client.receive(entry, out, (p) => progress.push(p)));
        expect(Buffer.concat(out.chunks)).toEqual(
          Buffer.from(failure === "empty end" ? new Uint8Array() : body),
        );
        expect(out.close).toHaveBeenCalledTimes(1);
        expect(out.abort).not.toHaveBeenCalled();
        expect(
          r.requests.filter((q) => q.type === "get").map((q) => q.offset),
        ).toEqual([0, failure === "torn frame" ? CHUNK : entry.size]);
        expect(r.events.filter((e) => e.type === "uses")).toEqual([
          { type: "uses", count: 1, limit: 1 },
        ]);
        expect(progress.some((p) => p.recovery?.phase === "reconnecting")).toBe(
          true,
        );
        expect(
          progress.every((p, i) => i === 0 || p.bytes >= progress[i - 1].bytes),
        ).toBe(true);
        const sent = r.events.filter(
          (e) => e.type === "upload" && e.transfer.state === "sent",
        );
        expect(sent.at(-1)).toMatchObject({
          transfer: {
            recipient: 1,
            ...(entry.size
              ? { resumedFrom: failure === "torn frame" ? CHUNK : entry.size }
              : {}),
          },
        });
      } finally {
        r.stop();
      }
    },
  );

  it("keeps a partial file for a six-hour outage and continues the rest of a ZIP", async () => {
    vi.useFakeTimers();
    const r = rig();
    let writes = 0;
    r.network.beforeWrite = async (frame, connection, conn) => {
      if (connection === 1 && frame[0] === 2 && ++writes === 2) {
        r.network.online = false;
        conn.close();
        throw new Error("offline");
      }
    };
    try {
      const { manifest } = await r.start();
      const out = capture();
      const progress: Progress[] = [];
      const task = downloadZip(r.client, manifest.entries, out, (p) =>
        progress.push(p),
      );
      const result = task.catch((error) => error);
      await vi.waitFor(() => expect(progress.at(-1)?.recovery).toBeDefined());
      await vi.advanceTimersByTimeAsync(6 * 60 * 60_000);
      expect(progress.at(-1)).toMatchObject({
        bytes: CHUNK,
        recovery: { phase: "waiting" },
      });
      expect(out.abort).not.toHaveBeenCalled();
      expect(out.close).not.toHaveBeenCalled();
      // Backoff is capped: about one attempt a minute, not a tight offline loop.
      expect(r.transport.dial).toHaveBeenCalledTimes(365);
      r.network.online = true;
      r.client.retryNow();
      expect(await settled(result)).toBeUndefined();
      const unpacked = unzipSync(Buffer.concat(out.chunks));
      expect(unpacked["first.bin"]).toEqual(body);
      expect(unpacked["second.bin"]).toEqual(body.slice(0, 79));
      expect(unpacked.empty).toHaveLength(0);
      expect(out.close).toHaveBeenCalledTimes(1);
      expect(r.events.filter((e) => e.type === "uses")).toHaveLength(1);
    } finally {
      r.stop();
    }
  });

  it("reconnects between separate files without repeating a completed file", async () => {
    vi.useFakeTimers();
    const r = rig();
    try {
      const { manifest } = await r.start();
      const first = capture(),
        second = capture();
      await r.client.receive(manifest.entries[0], first);
      r.connections[0].close();
      await settled(r.client.receive(manifest.entries[1], second));
      expect(first.close).toHaveBeenCalledTimes(1);
      expect(first.abort).not.toHaveBeenCalled();
      expect(Buffer.concat(second.chunks)).toEqual(
        Buffer.from(body.slice(0, 79)),
      );
      expect(
        r.requests.filter(
          (q) => q.type === "get" && q.id === manifest.entries[0].id,
        ),
      ).toHaveLength(1);
    } finally {
      r.stop();
    }
  });

  it("cancels immediately during a long wait and releases the partial destination", async () => {
    vi.useFakeTimers();
    const r = rig();
    try {
      const { manifest } = await r.start();
      r.network.online = false;
      r.connections[0].close();
      const out = capture();
      const task = r.client
        .receive(manifest.entries[0], out)
        .catch((error) => error);
      await vi.advanceTimersByTimeAsync(70_000);
      const dials = vi.mocked(r.transport.dial).mock.calls.length;
      r.client.close();
      expect(await settled(task)).toMatchObject({
        message: "Download cancelled.",
      });
      await vi.advanceTimersByTimeAsync(3_600_000);
      expect(r.transport.dial).toHaveBeenCalledTimes(dials);
      expect(out.abort).toHaveBeenCalledTimes(1);
      expect(out.close).not.toHaveBeenCalled();
    } finally {
      r.stop();
    }
  });

  it("never extends timed expiry during an outage", async () => {
    vi.useFakeTimers();
    const r = rig({ minutes: 1 });
    try {
      const { manifest } = await r.start();
      r.connections[0].close();
      r.network.online = false;
      const out = capture();
      const task = r.client
        .receive(manifest.entries[0], out)
        .catch((error) => error);
      await vi.advanceTimersByTimeAsync(60_001 + EXPIRY_REFRESH_GRACE);
      expect(await task).toMatchObject({
        message: expect.stringMatching(/expired/),
      });
      expect(out.abort).toHaveBeenCalledTimes(1);
      expect(out.close).not.toHaveBeenCalled();
      expect(r.events).toContainEqual({ type: "expired", reason: "time" });
    } finally {
      r.stop();
    }
  });

  it.each(["write", "close"])(
    "does not retry a destination %s AbortError",
    async (operation) => {
      const r = rig();
      try {
        const { manifest } = await r.start();
        const out = capture();
        out[operation as "write" | "close"].mockRejectedValue(
          new DOMException("The process was aborted", "AbortError"),
        );
        await expect(
          r.client.receive(manifest.entries[0], out),
        ).rejects.toThrow(/could not save/);
        expect(r.transport.dial).toHaveBeenCalledTimes(1);
        expect(out.abort).toHaveBeenCalledTimes(1);
      } finally {
        r.stop();
      }
    },
  );

  it("rejects a changed source prefix instead of combining two file versions", async () => {
    vi.useFakeTimers();
    const r = rig();
    let writes = 0;
    r.network.beforeWrite = async (frame, id, conn) => {
      if (id === 1 && frame[0] === 2 && ++writes === 2) {
        r.share.files.set(
          r.share.entries[0].id,
          file("first.bin", new Uint8Array(body.length).fill(99)),
        );
        conn.close();
        throw new Error("drop");
      }
    };
    try {
      const { manifest } = await r.start();
      const out = capture();
      await expect(
        settled(r.client.receive(manifest.entries[0], out)),
      ).rejects.toThrow(/file changed/);
      expect(out.abort).toHaveBeenCalledTimes(1);
      expect(out.close).not.toHaveBeenCalled();
      expect(r.transport.dial).toHaveBeenCalledTimes(2);
    } finally {
      r.stop();
    }
  });

  it("never retries invalid frames or checksum failures", async () => {
    const r = rig();
    r.network.beforeWrite = async (frame) => {
      if (frame[0] === 2) frame[5] ^= 1;
    };
    try {
      const { manifest } = await r.start();
      const out = capture();
      await expect(r.client.receive(manifest.entries[0], out)).rejects.toThrow(
        /verification/,
      );
      expect(r.transport.dial).toHaveBeenCalledTimes(1);
      expect(out.close).not.toHaveBeenCalled();
    } finally {
      r.stop();
    }
  });

  it("excludes previously received bytes from the resumed sender traffic counter", async () => {
    const commit = vi.fn();
    const reporter = uploadActivityReporter(commit);
    const entry = createShare([file("test.bin", body)]).entries[0];
    reporter.report({
      id: 1,
      recipient: 1,
      entry,
      bytes: CHUNK,
      total: body.length,
      resumedFrom: CHUNK,
      state: "sending",
    });
    expect(commit.mock.lastCall?.[0].bytesSent).toBe(0);
    reporter.report({
      id: 1,
      recipient: 1,
      entry,
      bytes: body.length,
      total: body.length,
      resumedFrom: CHUNK,
      state: "sent",
    });
    expect(commit.mock.lastCall?.[0].bytesSent).toBe(body.length - CHUNK);
    reporter.dispose();
  });
});

describe("resume capability security and lifecycle", () => {
  it("requires the original share secret as well as a valid resume ticket", async () => {
    const r = rig();
    try {
      const { invite } = await r.start();
      const hello = r.requests.find((q) => q.type === "hello")!;
      expect(hello.resume).toBe(true);
      const peer = new Wire(await r.transport.dial(invite.address));
      await peer.sendJSON({
        type: "hello",
        version: 1,
        token: invite.token,
        resume: "0".repeat(64),
      });
      await expect(peer.json()).rejects.toThrow(/session has ended/);
      peer.close();
      expect(r.events.filter((e) => e.type === "uses")).toHaveLength(1);
    } finally {
      r.stop();
    }
  });

  it.each([-1, 1, CHUNK * 10, 1.5, "65536"])(
    "rejects invalid offset %s",
    async (offset) => {
      const r = rig({ maxUses: 2 });
      try {
        const { invite } = await r.start();
        const peer = new Wire(await r.transport.dial(invite.address));
        await peer.sendJSON({
          type: "hello",
          version: 1,
          token: invite.token,
          resume: true,
        });
        const manifest = await peer.json();
        const entry = (manifest.entries as { id: string }[])[0];
        await peer.sendJSON({
          type: "get",
          id: entry.id,
          offset,
          prefixSha256: bytesToHex(sha256(body.subarray(0, CHUNK))),
        });
        await expect(peer.json()).rejects.toThrow(/resume offset/);
        peer.close();
        expect(r.events.some((e) => e.type === "upload")).toBe(false);
      } finally {
        r.stop();
      }
    },
  );

  it("retains only a bounded number of paused visits", async () => {
    const r = rig({ maxUses: MAX_RESUME_VISITS + 1 });
    try {
      const { invite } = await r.start();
      r.client.close();
      for (let i = 1; i < MAX_RESUME_VISITS; i++) {
        const client = new ShareClient(r.transport);
        await client.connect(invite);
        client.close();
        await Promise.resolve();
      }
      await expect(
        new ShareClient(r.transport).connect(invite),
      ).rejects.toThrow(/too many paused/);
      expect(r.events.filter((e) => e.type === "uses")).toHaveLength(
        MAX_RESUME_VISITS,
      );
    } finally {
      r.stop();
    }
  });

  it("treats only an aborted save picker as user cancellation", async () => {
    vi.stubGlobal("window", {
      showSaveFilePicker: async () => {
        throw new DOMException("cancel", "AbortError");
      },
    });
    await expect(chooseSink("x", 1)).rejects.toBeInstanceOf(DownloadCancelled);
    vi.stubGlobal("window", {
      showSaveFilePicker: async () => ({
        createWritable: async () => {
          throw new DOMException("disk", "AbortError");
        },
      }),
    });
    await expect(chooseSink("x", 1)).rejects.toMatchObject({
      name: "AbortError",
    });
  });
});

describe("recovery race and validation regressions", () => {
  it("closes a dial that completes after the receiver cancels", async () => {
    let finish!: (conn: Connection) => void;
    const dial = new Promise<Connection>((resolve) => {
      finish = resolve;
    });
    const client = new ShareClient({ listen: vi.fn(), dial: () => dial });
    const task = client
      .connect({ address: "synthetic", token: "synthetic" })
      .catch((error) => error);
    client.close();
    expect(await task).toMatchObject({ message: "Download cancelled." });
    const close = vi.fn();
    finish({ port: 1443, read: vi.fn(), write: vi.fn(), close });
    await vi.waitFor(() => expect(close).toHaveBeenCalledTimes(1));
    expect(client.manifest).toBeUndefined();
  });

  it("replaces a stalled stream at 30 seconds even when the sender extends the share", async () => {
    vi.useFakeTimers();
    const r = rig({ minutes: 1 });
    let release!: () => void;
    const stalled = new Promise<void>((resolve) => {
      release = resolve;
    });
    try {
      const { manifest } = await r.start();
      // Pause the source read so the real expiry update can cross the wire.
      const source = r.share.files.get(manifest.entries[0].id)!;
      const first = source.slice(0, CHUNK);
      const second = source.slice(CHUNK, 2 * CHUNK);
      const read = second.arrayBuffer.bind(second);
      vi.spyOn(second, "arrayBuffer").mockImplementationOnce(async () => {
        await stalled;
        return read();
      });
      vi.spyOn(source, "slice")
        .mockReturnValueOnce(first)
        .mockReturnValueOnce(second);
      const out = capture();
      const progress: Progress[] = [];
      const task = r.client.receive(manifest.entries[0], out, (p) =>
        progress.push(p),
      );
      const result = task.catch((error) => error);
      await vi.advanceTimersByTimeAsync(29_000);
      const extended = r.host.extend(1);
      await vi.advanceTimersByTimeAsync(999);
      expect(r.client.manifest?.expiresAt).toBe(extended);
      expect(progress.at(-1)?.bytes).toBe(CHUNK);
      expect(progress.at(-1)?.recovery).toBeUndefined();
      await vi.advanceTimersByTimeAsync(1);
      expect(progress.at(-1)?.recovery).toBeDefined();
      await vi.advanceTimersByTimeAsync(1000);
      expect(await result).toBeUndefined();
      expect(Buffer.concat(out.chunks)).toEqual(Buffer.from(body));
      expect(r.events.filter((e) => e.type === "uses")).toHaveLength(1);
      expect(
        r.events.filter((e) => e.type === "peers").every((e) => e.count <= 1),
      ).toBe(true);
    } finally {
      release();
      r.stop();
    }
  });

  it.each([
    { bytes: 8192, at: 29_000, retry: 35_000 },
    { bytes: 8191, at: 29_000, retry: 30_000 },
    { bytes: 1, at: 29_000, retry: 30_000, stale: 8192 },
    { bytes: 8192, at: 24_000, retry: 30_000 },
  ])(
    "checks the rate and freshness of a torn chunk ($bytes bytes at $at ms)",
    async ({ bytes, at, retry, stale = 0 }) => {
      vi.useFakeTimers();
      const r = rig();
      let writes = 0;
      r.network.beforeWrite = async (frame, id, conn) => {
        if (id !== 1 || frame[0] !== 2 || ++writes !== 2) return;
        // A fresh trickle cannot make earlier bytes count outside the window.
        const prefix = stale ? 5 + stale : 0;
        if (prefix) await conn.write(frame.subarray(0, prefix));
        await new Promise((resolve) => setTimeout(resolve, at));
        const end = 5 + stale + bytes;
        await conn.write(frame.subarray(prefix, end));
        await new Promise((resolve) => setTimeout(resolve, 60_000));
        return frame.subarray(end);
      };
      try {
        const { manifest } = await r.start();
        const out = capture();
        const progress: Progress[] = [];
        const task = r.client.receive(manifest.entries[0], out, (p) =>
          progress.push(p),
        );
        await vi.advanceTimersByTimeAsync(retry - 1);
        expect(progress.at(-1)?.recovery).toBeUndefined();
        expect(out.chunks).toHaveLength(1);
        await vi.advanceTimersByTimeAsync(1);
        expect(progress.at(-1)).toMatchObject({
          bytes: CHUNK,
          recovery: { attempt: 1 },
        });
        await vi.advanceTimersByTimeAsync(1000);
        await task;
        expect(
          r.requests.filter((q) => q.type === "get").map((q) => q.offset),
        ).toEqual([0, CHUNK]);
        expect(Buffer.concat(out.chunks)).toEqual(Buffer.from(body));
      } finally {
        r.stop();
      }
    },
  );

  it.each([true, false])(
    "waits for advancing fragments up to 120 seconds (finishes in time: %s)",
    async (finishes) => {
      vi.useFakeTimers();
      const r = rig();
      let writes = 0;
      r.network.beforeWrite = async (frame, id, conn) => {
        if (id !== 1 || frame[0] !== 2 || ++writes !== 2) return;
        // 3 KiB every five seconds, enough to defer every early check.
        await new Promise((resolve) => setTimeout(resolve, 14_000));
        let offset = 0;
        for (let i = 0; i < 21; i++) {
          await new Promise((resolve) => setTimeout(resolve, 5000));
          await conn.write(frame.subarray(offset, offset + 3072));
          offset += 3072;
        }
        if (!finishes)
          await new Promise((resolve) => setTimeout(resolve, 2000));
        return frame.subarray(offset);
      };
      try {
        const { manifest } = await r.start();
        const out = capture();
        const progress: Progress[] = [];
        const task = r.client.receive(manifest.entries[0], out, (p) =>
          progress.push(p),
        );
        await vi.advanceTimersByTimeAsync(119_999);
        expect(progress.some((p) => p.recovery)).toBe(false);
        await vi.advanceTimersByTimeAsync(1);
        expect(Boolean(progress.at(-1)?.recovery)).toBe(!finishes);
        await vi.advanceTimersByTimeAsync(1000);
        await task;
        expect(r.transport.dial).toHaveBeenCalledTimes(finishes ? 1 : 2);
        expect(Buffer.concat(out.chunks)).toEqual(Buffer.from(body));
      } finally {
        r.stop();
      }
    },
  );

  it("allows one early retry per offset and re-arms after a successful write", async () => {
    vi.useFakeTimers();
    const r = rig();
    let writes = 0;
    r.network.beforeWrite = async (frame, id) => {
      if (frame[0] !== 2) return;
      if (id === 1 || (id === 2 && ++writes <= 2))
        await new Promise((resolve) =>
          setTimeout(resolve, id === 2 && writes === 1 ? 40_000 : 60_000),
        );
    };
    try {
      const { manifest } = await r.start();
      const out = capture();
      const task = r.client.receive(manifest.entries[0], out);
      // Initial stall at zero, one-second backoff, then 40 s to save a chunk.
      await vi.advanceTimersByTimeAsync(71_001);
      expect(r.transport.dial).toHaveBeenCalledTimes(2);
      expect(out.chunks).toHaveLength(1);
      await vi.advanceTimersByTimeAsync(32_000);
      expect(
        r.requests.filter((q) => q.type === "get").map((q) => q.offset),
      ).toEqual([0, 0, CHUNK]);
      await task;
      expect(Buffer.concat(out.chunks)).toEqual(Buffer.from(body));
      expect(out.close).toHaveBeenCalledTimes(1);
    } finally {
      r.stop();
    }
  });

  it.each(["legacy data", "prefix check", "end"])(
    "preserves the longer deadline for %s",
    async (stage) => {
      vi.useFakeTimers();
      const r = rig({ legacy: stage === "legacy data" });
      let writes = 0;
      r.network.beforeWrite = async (frame, id, conn) => {
        const type =
          frame[0] === 1
            ? JSON.parse(new TextDecoder().decode(frame.subarray(5))).type
            : "data";
        if (
          stage === "prefix check" &&
          id === 1 &&
          type === "data" &&
          ++writes === 2
        )
          conn.close();
        if (
          (stage === "legacy data" && type === "data" && ++writes === 1) ||
          (stage === "prefix check" && id === 2 && type === "start") ||
          (stage === "end" && type === "end")
        )
          await new Promise((resolve) => setTimeout(resolve, 45_000));
      };
      try {
        const { manifest } = await r.start();
        const out = capture();
        const task = r.client.receive(manifest.entries[0], out);
        await vi.advanceTimersByTimeAsync(47_000);
        await task;
        expect(r.transport.dial).toHaveBeenCalledTimes(
          stage === "prefix check" ? 2 : 1,
        );
        expect(Buffer.concat(out.chunks).equals(body)).toBe(true);
        expect(out.close).toHaveBeenCalledTimes(1);
      } finally {
        r.stop();
      }
    },
  );

  it("rejects changed metadata on a fresh stream before resuming output", async () => {
    vi.useFakeTimers();
    const r = rig();
    try {
      const { manifest } = await r.start();
      r.connections[0].close();
      r.share.entries[0].modified++;
      const out = capture();
      await expect(
        settled(r.client.receive(manifest.entries[0], out)),
      ).rejects.toThrow(/share changed/);
      expect(out.write).not.toHaveBeenCalled();
      expect(out.abort).toHaveBeenCalledTimes(1);
    } finally {
      r.stop();
    }
  });

  it("reports unreadable source files without retrying forever", async () => {
    const r = rig();
    try {
      const { manifest } = await r.start();
      const source = r.share.files.get(manifest.entries[0].id)!;
      vi.spyOn(source, "slice").mockImplementation(() => {
        throw new DOMException("gone", "NotReadableError");
      });
      const out = capture();
      await expect(r.client.receive(manifest.entries[0], out)).rejects.toThrow(
        /no longer readable/,
      );
      expect(r.transport.dial).toHaveBeenCalledTimes(1);
      expect(out.abort).toHaveBeenCalledTimes(1);
    } finally {
      r.stop();
    }
  });

  it("does not allow a stolen ticket without the share secret, or reuse after graceful departure", async () => {
    const r = rig({ maxUses: 2 });
    try {
      const { invite } = await r.start();
      const peer = new Wire(await r.transport.dial(invite.address));
      await peer.sendJSON({
        type: "hello",
        version: 1,
        token: invite.token,
        resume: true,
      });
      const { resumeToken } = await peer.json();
      const bad = new Wire(await r.transport.dial(invite.address));
      await bad.sendJSON({
        type: "hello",
        version: 1,
        token: "0".repeat(64),
        resume: resumeToken,
      });
      await expect(bad.json()).rejects.toThrow(/Connection closed/);
      bad.close();
      await peer.sendJSON({ type: "bye" });
      expect(await peer.json()).toEqual({ type: "bye" });
      peer.close();
      const replay = new Wire(await r.transport.dial(invite.address));
      await replay.sendJSON({
        type: "hello",
        version: 1,
        token: invite.token,
        resume: resumeToken,
      });
      await expect(replay.json()).rejects.toThrow(/session has ended/);
      replay.close();
      expect(r.events.filter((e) => e.type === "uses")).toHaveLength(2);
    } finally {
      r.stop();
    }
  });
});
