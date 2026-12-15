import { afterEach, describe, expect, it, vi } from "vitest";
import { File } from "node:buffer";
import { createShare } from "../src/lib/model";
import {
  ShareClient,
  ShareHost,
  EXPIRY_REFRESH_GRACE,
  type HostTransfer,
  type Sink,
} from "../src/lib/session";
import { type Transport } from "../src/lib/transport";
import { CHUNK, Wire } from "../src/lib/wire";
import {
  UPLOAD_HISTORY_LIMIT,
  uploadActivityReporter,
} from "../src/lib/upload-activity";
import { memoryTransport } from "./helpers";

afterEach(() => vi.useRealTimers());
const file = (name: string, size: number) =>
  new File([new Uint8Array(size)], name) as unknown as globalThis.File;
const sink = (): Sink => ({
  write: async () => {},
  close: async () => {},
  abort: async () => {},
});
function deferred() {
  let resolve!: () => void;
  const promise = new Promise<void>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}
function controlledTransport(
  beforeWrite: (data: Uint8Array) => Promise<void>,
): Transport {
  const transport = memoryTransport();
  return {
    ...transport,
    listen: (accept) =>
      transport.listen((conn) =>
        accept({
          ...conn,
          write: async (data) => {
            await beforeWrite(data);
            await conn.write(data);
          },
        }),
      ),
  };
}

describe("sender transfer events", () => {
  it("counts only resolved writes and waits for the end frame before reporting Sent", async () => {
    const body = deferred(),
      end = deferred(),
      atBody = deferred(),
      atEnd = deferred();
    const transport = controlledTransport(async (data) => {
      if (data[0] === 2) {
        atBody.resolve();
        await body.promise;
      } else if (
        JSON.parse(new TextDecoder().decode(data.subarray(5))).type === "end"
      ) {
        atEnd.resolve();
        await end.promise;
      }
    });
    const events: HostTransfer[] = [];
    const host = new ShareHost(
      createShare([file("test.bin", CHUNK)]),
      { minutes: null, maxUses: null },
      (e) => {
        if (e.type === "upload") events.push(e.transfer);
      },
      transport,
    );
    const client = new ShareClient(transport);
    try {
      const manifest = await client.connect(await host.start());
      const download = client.receive(manifest.entries[0], sink());
      await atBody.promise;
      expect(events.map((e) => [e.bytes, e.state])).toEqual([[0, "sending"]]);
      body.resolve();
      await atEnd.promise;
      expect(events.at(-1)).toMatchObject({
        bytes: CHUNK,
        total: CHUNK,
        state: "sending",
      });
      end.resolve();
      await download;
      expect(events.at(-1)).toMatchObject({ bytes: CHUNK, state: "sent" });
      expect(new Set(events.map((e) => e.id)).size).toBe(1);
    } finally {
      body.resolve();
      end.resolve();
      host.stop();
      client.close();
    }
  });

  it("keeps concurrent recipients and repeat requests for the same file distinct", async () => {
    const gate = deferred(),
      both = deferred();
    let writes = 0;
    const transport = controlledTransport(async (data) => {
      if (data[0] === 2 && ++writes <= 2) {
        if (writes === 2) both.resolve();
        await gate.promise;
      }
    });
    const events: HostTransfer[] = [];
    const host = new ShareHost(
      createShare([file("same.bin", 17)]),
      { minutes: null, maxUses: null },
      (e) => {
        if (e.type === "upload") events.push(e.transfer);
      },
      transport,
    );
    const clients = [new ShareClient(transport), new ShareClient(transport)];
    try {
      const invite = await host.start();
      const manifests = await Promise.all(
        clients.map((client) => client.connect(invite)),
      );
      const downloads = clients.map((client, i) =>
        client.receive(manifests[i].entries[0], sink()),
      );
      await both.promise;
      expect(events.map((e) => e.recipient)).toEqual([1, 2]);
      expect(new Set(events.map((e) => e.id)).size).toBe(2);
      gate.resolve();
      await Promise.all(downloads);
      await clients[0].receive(manifests[0].entries[0], sink());
      const finished = events.filter((e) => e.state === "sent");
      expect(finished).toHaveLength(3);
      expect(new Set(finished.map((e) => e.id)).size).toBe(3);
      expect(finished.at(-1)?.recipient).toBe(1);
    } finally {
      gate.resolve();
      host.stop();
      clients.forEach((c) => c.close());
    }
  });

  it.each(["stop", "disconnect", "expiry"])(
    "marks a pending write interrupted on %s without late completion",
    async (reason) => {
      if (reason === "expiry") vi.useFakeTimers();
      const gate = deferred(),
        writing = deferred();
      const transport = controlledTransport(async (data) => {
        if (data[0] === 2) {
          writing.resolve();
          await gate.promise;
        }
      });
      const events: HostTransfer[] = [];
      const host = new ShareHost(
        createShare([file("large.bin", CHUNK * 2)]),
        { minutes: 1, maxUses: null },
        (e) => {
          if (e.type === "upload") events.push(e.transfer);
        },
        transport,
      );
      const client = new ShareClient(transport);
      try {
        const manifest = await client.connect(await host.start());
        const download = client
          .receive(manifest.entries[0], sink())
          .catch((error) => error);
        await writing.promise;
        if (reason === "stop") {
          host.stop();
          client.close();
        } else if (reason === "disconnect") client.close();
        else {
          // The receiver replaces the silent stream before the share expires.
          // The replacement must get its own terminal event at expiry.
          await vi.advanceTimersByTimeAsync(31_001);
          expect(events.map((event) => event.state)).toEqual([
            "sending",
            "interrupted",
            "sending",
          ]);
          await vi.advanceTimersByTimeAsync(28_999);
          expect(events.at(-1)?.state).toBe("interrupted");
          await vi.advanceTimersByTimeAsync(EXPIRY_REFRESH_GRACE);
        }
        gate.resolve();
        expect(await download).toBeInstanceOf(Error);
        // Let the host's failed write unwind after the client closes its sink.
        for (let i = 0; i < 20; i++) await Promise.resolve();
        const started = events
          .filter((e) => e.state === "sending")
          .map((e) => e.id);
        expect(new Set(started).size).toBe(reason === "expiry" ? 2 : 1);
        expect(
          events.filter((e) => e.state === "interrupted").map((e) => e.id),
        ).toEqual(started);
        expect(events.every((e) => e.recipient === 1)).toBe(true);
        expect(events.at(-1)).toMatchObject({ bytes: 0, state: "interrupted" });
        expect(events.some((e) => e.state === "sent")).toBe(false);
      } finally {
        gate.resolve();
        host.stop();
        client.close();
      }
    },
  );

  it("reports empty files and fails a rejected final frame instead of claiming Sent", async () => {
    let rejectEnd = false;
    const transport = controlledTransport(async (data) => {
      if (
        rejectEnd &&
        data[0] === 1 &&
        JSON.parse(new TextDecoder().decode(data.subarray(5))).type === "end"
      )
        throw new Error("Synthetic connection failure");
    });
    const events: HostTransfer[] = [];
    const host = new ShareHost(
      createShare([file("empty.txt", 0)]),
      { minutes: null, maxUses: null },
      (e) => {
        if (e.type === "upload") events.push(e.transfer);
      },
      transport,
    );
    const client = new ShareClient(transport);
    try {
      const manifest = await client.connect(await host.start());
      await client.receive(manifest.entries[0], sink());
      expect(events.map((e) => [e.bytes, e.state])).toEqual([
        [0, "sending"],
        [0, "sent"],
      ]);
      rejectEnd = true;
      await expect(
        client.receive(manifest.entries[0], sink(), (p) => {
          if (p.recovery) client.close();
        }),
      ).rejects.toThrow();
      expect(events.at(-1)).toMatchObject({ state: "interrupted" });
      expect(events.filter((e) => e.state === "sent")).toHaveLength(1);
    } finally {
      host.stop();
      client.close();
    }
  });

  it("creates no upload records for failed authentication or unselected file IDs", async () => {
    const transport = memoryTransport();
    const events: HostTransfer[] = [];
    const host = new ShareHost(
      createShare([file("selected.txt", 1)]),
      { minutes: null, maxUses: null },
      (e) => {
        if (e.type === "upload") events.push(e.transfer);
      },
      transport,
    );
    const invite = await host.start();
    try {
      await expect(
        new ShareClient(transport).connect({
          ...invite,
          token: "0".repeat(64),
        }),
      ).rejects.toThrow();
      const wire = new Wire(await transport.dial(invite.address));
      await wire.sendJSON({ type: "hello", version: 1, token: invite.token });
      await wire.json();
      await wire.sendJSON({ type: "get", id: "unselected" });
      await expect(wire.json()).rejects.toThrow();
      expect(events).toEqual([]);
    } finally {
      host.stop();
    }
  });
});

const record = (
  id: number,
  bytes = 0,
  state: HostTransfer["state"] = "sending",
): HostTransfer => ({
  id,
  recipient: 1,
  entry: {
    id: "same",
    path: "same.bin",
    kind: "file",
    size: 1000,
    modified: 0,
  },
  bytes,
  total: 1000,
  state,
});
describe("upload list presentation", () => {
  it("coalesces chunk updates across recipients but publishes lifecycle changes immediately", () => {
    vi.useFakeTimers();
    const commit = vi.fn();
    const reporter = uploadActivityReporter(commit);
    reporter.report(record(1));
    reporter.report({ ...record(2), recipient: 2 });
    for (let bytes = 1; bytes <= 500; bytes++) {
      reporter.report(record(1, bytes));
      reporter.report({ ...record(2, bytes), recipient: 2 });
    }
    expect(commit).toHaveBeenCalledTimes(2);
    vi.advanceTimersByTime(100);
    expect(commit.mock.lastCall![0].bytesSent).toBe(1000);
    reporter.report(record(1, 1000, "sent"));
    expect(commit.mock.lastCall![0].bytesSent).toBe(1500);
    expect(
      commit.mock.lastCall![0].transfers.map((t: HostTransfer) => t.id),
    ).toEqual([2, 1]);
    reporter.dispose();
  });
  it("retains active uploads and bounded history without dropping the total byte count", () => {
    const commit = vi.fn();
    const reporter = uploadActivityReporter(commit);
    reporter.report(record(1, 30));
    for (let id = 2; id <= 100; id++) {
      reporter.report(record(id));
      reporter.report(record(id, 1000, "sent"));
    }
    const result = commit.mock.lastCall![0];
    expect(result.transfers).toHaveLength(UPLOAD_HISTORY_LIMIT + 1);
    expect(result.transfers[0]).toMatchObject({
      id: 1,
      bytes: 30,
      state: "sending",
    });
    expect(result.bytesSent).toBe(99_030);
    reporter.report(record(1, 1000, "sent"));
    const finished = commit.mock.lastCall![0];
    expect(finished.transfers).toHaveLength(UPLOAD_HISTORY_LIMIT);
    expect(finished.transfers[0]).toMatchObject({ id: 1, state: "sent" });
    expect(finished.bytesSent).toBe(100_000);
    reporter.dispose();
  });
  it("flushes interruption and clears pending updates when a new share starts or the view unmounts", () => {
    vi.useFakeTimers();
    const commit = vi.fn();
    const reporter = uploadActivityReporter(commit);
    reporter.report(record(1));
    reporter.report(record(1, 500));
    reporter.interrupt();
    expect(commit.mock.lastCall![0].transfers[0]).toMatchObject({
      bytes: 500,
      state: "interrupted",
    });
    reporter.reset();
    vi.runAllTimers();
    expect(commit.mock.lastCall![0]).toEqual({ transfers: [], bytesSent: 0 });
    reporter.report(record(1));
    reporter.report(record(1, 200));
    reporter.dispose();
    const calls = commit.mock.calls.length;
    vi.runAllTimers();
    expect(commit).toHaveBeenCalledTimes(calls);
  });
});
