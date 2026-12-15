import { afterEach, describe, expect, it, vi } from "vitest";
import { File } from "node:buffer";
import { createShare } from "../src/lib/model";
import {
  ShareClient,
  ShareHost,
  EXPIRY_REFRESH_GRACE,
  type HostEvent,
} from "../src/lib/session";
import { CHUNK, Wire, type Connection } from "../src/lib/wire";
import type { Transport } from "../src/lib/transport";
import { connectionPair, memoryTransport } from "./helpers";

const body = new Uint8Array(CHUNK * 3 + 7).fill(29);
const file = () =>
  new File([body], "synthetic.bin", {
    lastModified: 1,
  }) as unknown as globalThis.File;
const gate = () => {
  let resolve!: () => void;
  const promise = new Promise<void>((r) => {
    resolve = r;
  });
  return { promise, resolve };
};
const sink = () => {
  const chunks: Uint8Array[] = [];
  return {
    chunks,
    write: vi.fn(async (bytes: Uint8Array) => {
      chunks.push(bytes);
    }),
    close: vi.fn(async () => {}),
    abort: vi.fn(async () => {}),
  };
};
afterEach(() => vi.useRealTimers());

function setup() {
  const base = memoryTransport();
  const network = { online: true };
  const connections: Connection[] = [];
  const transport: Transport = {
    ...base,
    dial: vi.fn(async (address) => {
      if (!network.online) throw new Error("offline");
      const conn = await base.dial(address);
      connections.push(conn);
      return conn;
    }),
  };
  const events: HostEvent[] = [];
  const expiry = vi.fn();
  const host = new ShareHost(
    createShare([file()]),
    { minutes: 1, maxUses: 2 },
    (e) => events.push(e),
    transport,
  );
  const client = new ShareClient(transport, expiry);
  return {
    host,
    client,
    transport,
    events,
    expiry,
    network,
    connections,
    stop() {
      client.close();
      host.stop();
    },
  };
}

describe("live share expiry extension", () => {
  it("updates idle recipients, preserves the invitation/use cap, and cancels the old timer", async () => {
    vi.useFakeTimers();
    const r = setup();
    const second = new ShareClient(r.transport);
    try {
      const invite = await r.host.start();
      await r.client.connect(invite);
      await second.connect(invite);
      const original = r.host.expiresAt!;
      expect(r.host.extend(15)).toBe(original + 15 * 60_000);
      await vi.waitFor(() =>
        expect(second.manifest?.expiresAt).toBe(r.host.expiresAt),
      );
      expect(r.client.manifest?.expiresAt).toBe(r.host.expiresAt);
      expect(r.host.token).toBe(invite.token);
      expect(r.events.filter((e) => e.type === "uses")).toHaveLength(2);
      await vi.advanceTimersByTimeAsync(60_001);
      expect(r.events.some((e) => e.type === "expired")).toBe(false);
      await expect(
        new ShareClient(r.transport).connect(invite),
      ).rejects.toThrow(/uses/);
      r.host.extend(null);
      await vi.waitFor(() => expect(r.client.manifest?.expiresAt).toBeNull());
      await vi.advanceTimersByTimeAsync(24 * 60 * 60_000);
      const out = sink();
      await r.client.receive(r.client.manifest!.entries[0], out);
      expect(Buffer.concat(out.chunks)).toEqual(Buffer.from(body));
      expect(out.close).toHaveBeenCalledTimes(1);
    } finally {
      second.close();
      r.stop();
    }
  });

  it("extends during a blocked destination write and finishes beyond the original deadline without reconnecting", async () => {
    vi.useFakeTimers();
    const r = setup(),
      writing = gate(),
      release = gate(),
      out = sink();
    out.write.mockImplementationOnce(async (bytes) => {
      out.chunks.push(bytes);
      writing.resolve();
      await release.promise;
    });
    try {
      const manifest = await r.client.connect(await r.host.start());
      const download = r.client.receive(manifest.entries[0], out);
      void download.catch(() => {});
      await writing.promise;
      r.host.extend(15);
      await vi.advanceTimersByTimeAsync(60_001);
      release.resolve();
      await vi.waitFor(() => expect(out.close).toHaveBeenCalledTimes(1));
      await download;
      expect(r.client.manifest!.expiresAt).toBe(r.host.expiresAt);
      expect(r.transport.dial).toHaveBeenCalledTimes(1);
      expect(Buffer.concat(out.chunks)).toEqual(Buffer.from(body));
      expect(out.abort).not.toHaveBeenCalled();
    } finally {
      release.resolve();
      r.stop();
    }
  });

  it("learns a missed extension on reconnect after the previous deadline, keeping its use", async () => {
    vi.useFakeTimers();
    const r = setup(),
      out = sink();
    try {
      const manifest = await r.client.connect(await r.host.start());
      r.connections[0].close();
      r.network.online = false;
      const task = r.client.receive(manifest.entries[0], out);
      const result = task.catch((error) => error);
      r.host.extend(15);
      await vi.advanceTimersByTimeAsync(70_000);
      expect(out.abort).not.toHaveBeenCalled();
      r.network.online = true;
      r.client.retryNow();
      await vi.waitFor(() => expect(out.close).toHaveBeenCalledTimes(1));
      expect(await result).toBeUndefined();
      expect(r.client.manifest!.expiresAt).toBe(r.host.expiresAt);
      expect(r.events.filter((e) => e.type === "uses")).toHaveLength(1);
    } finally {
      r.stop();
    }
  });

  it("expires on the extended deadline and never revives an ended share", async () => {
    vi.useFakeTimers();
    const r = setup();
    try {
      expect(() => r.host.extend(1)).toThrow(/ended/);
      await r.client.connect(await r.host.start());
      r.host.extend(1);
      await vi.advanceTimersByTimeAsync(120_001);
      expect(r.events).toContainEqual({ type: "expired", reason: "time" });
      expect(() => r.host.extend(null)).toThrow(/ended/);
    } finally {
      r.stop();
    }
  });

  it.each([0, -1, 0.5, NaN, Infinity, 1441, 1440])(
    "rejects invalid or over-horizon extension %s without changing policy",
    async (minutes) => {
      const r = setup();
      try {
        await r.host.start();
        const expiry = r.host.expiresAt;
        expect(() => r.host.extend(minutes)).toThrow();
        expect(r.host.expiresAt).toBe(expiry);
        r.host.stop();
        expect(() => r.host.extend(1)).toThrow(/ended/);
      } finally {
        r.stop();
      }
    },
  );

  it("keeps legacy recipients on their original framing and warns the sender", async () => {
    const r = setup();
    let peer: Wire | undefined;
    try {
      const invite = await r.host.start();
      peer = new Wire(await r.transport.dial(invite.address));
      await peer.sendJSON({ type: "hello", version: 1, token: invite.token });
      const manifest = await peer.json();
      expect(manifest.expiryUpdates).toBeUndefined();
      r.host.extend(15);
      expect(r.events.at(-1)).toMatchObject({
        type: "expiry",
        legacyRecipients: 1,
      });
      await peer.sendJSON({ type: "get", id: r.host.share.entries[0].id });
      expect((await peer.json()).type).toBe("start");
      expect((await peer.read()).type).toBe(2);
    } finally {
      peer?.close();
      r.stop();
    }
  });
});

describe("expiry protocol boundaries", () => {
  it("coalesces repeated extensions behind a stalled policy write", async () => {
    const base = memoryTransport(),
      blocked = gate(),
      release = gate();
    let policyWrites = 0;
    const transport: Transport = {
      ...base,
      listen: (accept) =>
        base.listen((conn) =>
          accept({
            ...conn,
            async write(frame) {
              if (
                frame[0] === 1 &&
                JSON.parse(new TextDecoder().decode(frame.subarray(5))).type ===
                  "expiry"
              ) {
                if (++policyWrites === 1) {
                  blocked.resolve();
                  await release.promise;
                }
              }
              await conn.write(frame);
            },
          }),
        ),
    };
    const host = new ShareHost(
      createShare([file()]),
      { minutes: 1, maxUses: null },
      () => {},
      transport,
    );
    const client = new ShareClient(transport);
    try {
      await client.connect(await host.start());
      host.extend(1);
      await blocked.promise;
      for (let i = 0; i < 50; i++) host.extend(1);
      expect(policyWrites).toBe(1);
      release.resolve();
      await vi.waitFor(() =>
        expect(client.manifest!.expiresAt).toBe(host.expiresAt),
      );
      expect(policyWrites).toBe(2);
    } finally {
      release.resolve();
      client.close();
      host.stop();
    }
  });

  it("delivers an extension made while the manifest frame is blocked", async () => {
    const base = memoryTransport(),
      blocked = gate(),
      release = gate();
    const transport: Transport = {
      ...base,
      listen: (accept) =>
        base.listen((conn) =>
          accept({
            ...conn,
            async write(frame) {
              if (
                frame[0] === 1 &&
                JSON.parse(new TextDecoder().decode(frame.subarray(5))).type ===
                  "manifest"
              ) {
                blocked.resolve();
                await release.promise;
              }
              await conn.write(frame);
            },
          }),
        ),
    };
    const host = new ShareHost(
      createShare([file()]),
      { minutes: 1, maxUses: null },
      () => {},
      transport,
    );
    const client = new ShareClient(transport);
    try {
      const connecting = client.connect(await host.start());
      await blocked.promise;
      host.extend(15);
      release.resolve();
      await connecting;
      await vi.waitFor(() =>
        expect(client.manifest!.expiresAt).toBe(host.expiresAt),
      );
      const out = sink();
      await client.receive(client.manifest!.entries[0], out);
      expect(Buffer.concat(out.chunks)).toEqual(Buffer.from(body));
    } finally {
      release.resolve();
      client.close();
      host.stop();
    }
  });

  it("serializes large fragmented control frames with concurrent file/policy writes", async () => {
    const [a, b] = connectionPair(1009);
    const writer = new Wire(a),
      reader = new Wire(b);
    try {
      const large = { type: "manifest", padding: "a".repeat(CHUNK * 3) };
      const writes = Promise.all([
        writer.sendJSON(large),
        writer.send(2, body.subarray(0, CHUNK)),
        writer.sendJSON({ type: "expiry", expiresAt: null }),
      ]);
      expect(await reader.json()).toEqual(large);
      expect((await reader.read()).data).toEqual(body.subarray(0, CHUNK));
      expect(await reader.json()).toEqual({ type: "expiry", expiresAt: null });
      await writes;
    } finally {
      writer.close();
      reader.close();
    }
  });

  it.each(["shorter", "invalid", "expired", "never-to-timed"])(
    "fails closed on a %s expiry update",
    async (scenario) => {
      const [a, b] = connectionPair();
      const peer = new Wire(a);
      const client = new ShareClient({ listen: vi.fn(), dial: async () => b });
      const share = createShare([file()]);
      const expiry = Date.now() + 60_000;
      const serving = (async () => {
        await peer.json();
        await peer.sendJSON({
          type: "manifest",
          version: 1,
          entries: share.entries,
          expiresAt: scenario === "never-to-timed" ? null : expiry,
          expiryUpdates: true,
        });
      })();
      try {
        await client.connect({ address: "synthetic", token: "synthetic" });
        await serving;
        await peer.sendJSON({
          type: "expiry",
          expiresAt:
            scenario === "invalid"
              ? "never"
              : scenario === "expired"
                ? 0
                : expiry - 1000,
        });
        const out = sink();
        await expect(client.receive(share.entries[0], out)).rejects.toThrow(
          /Invalid share expiry/,
        );
        expect(out.write).not.toHaveBeenCalled();
        expect(out.abort).toHaveBeenCalledTimes(1);
      } finally {
        peer.close();
        client.close();
      }
    },
  );

  it("does not commit after an unrenewed deadline, even with a valid file already buffered", async () => {
    vi.useFakeTimers();
    const r = setup(),
      out = sink(),
      release = gate(),
      writing = gate();
    out.write.mockImplementationOnce(async (bytes) => {
      out.chunks.push(bytes);
      writing.resolve();
      await release.promise;
    });
    try {
      const manifest = await r.client.connect(await r.host.start());
      const result = r.client
        .receive(manifest.entries[0], out)
        .catch((error) => error);
      await writing.promise;
      await vi.advanceTimersByTimeAsync(60_001);
      release.resolve();
      await vi.advanceTimersByTimeAsync(EXPIRY_REFRESH_GRACE);
      expect(await result).toBeInstanceOf(Error);
      expect(out.close).not.toHaveBeenCalled();
      expect(out.abort).toHaveBeenCalledTimes(1);
    } finally {
      release.resolve();
      r.stop();
    }
  });
});
