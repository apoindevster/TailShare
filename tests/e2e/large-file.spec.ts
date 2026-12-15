import {
  chromium,
  devices,
  test,
  expect,
  type BrowserContext,
  type Page,
} from "@playwright/test";
import { spawn } from "node:child_process";
import { createHash, randomFillSync } from "node:crypto";
import { open, rm, writeFile } from "node:fs/promises";
import { createInterface } from "node:readline";

test.use({ trace: "off", screenshot: "off", video: "off" });
const block = 4 * 1024 * 1024;

// Keep the 1 GB fixture out of Playwright's protocol and the Node heap.
async function makeSource(path: string, size: number) {
  const file = await open(path, "wx");
  const hashes: string[] = [];
  try {
    const buffer = Buffer.alloc(block);
    for (let offset = 0; offset < size; offset += block) {
      const bytes = randomFillSync(
        buffer.subarray(0, Math.min(block, size - offset)),
      );
      hashes.push(createHash("sha256").update(bytes).digest("hex"));
      await file.writeFile(bytes);
    }
    return hashes;
  } finally {
    await file.close();
  }
}

type DiskStats = {
  saved: number;
  writes: number;
  writeMs: number;
  maxWriteMs: number;
  maxGapMs: number;
  gaps: { after: number; ms: number }[];
  earlyRetries: number;
  deferred: boolean;
  pacedBytes: number;
  transportBytes: number;
  longestReadMs: number;
  dials: { ms: number; outcome: "connecting" | "opened" | "failed" }[];
  lastWrite: number;
  outageAt: number;
  outageMs: number;
  nextEightMiBMs: number;
  severedAt: number;
  requests: { offset: number; saved: number; ms: number }[];
  milestones: { bytes: number; ms: number }[];
  finished: boolean;
};
declare global {
  interface Window {
    diskStats: DiskStats;
    interruptRelay(): Promise<void>;
    prefixChecks: { offset: number; ms: number }[];
  }
}

// Use real Chromium disk writes, substituting only the OS save dialog.
// The receiver is a disposable persistent profile so OPFS is disk-backed.
async function installWriter(
  page: Page,
  options: {
    size: number;
    faults: boolean;
    earlyRetry: "read" | "chunk" | "adaptive" | undefined;
    severStream: boolean;
    slowBps: number;
    faultPercent: number;
    minimumKiB: number;
  },
) {
  await page.evaluate(
    ({
      size,
      faults,
      earlyRetry,
      severStream,
      slowBps,
      faultPercent,
      minimumKiB,
    }) => {
      const stats: DiskStats = (window.diskStats = {
        saved: 0,
        writes: 0,
        writeMs: 0,
        maxWriteMs: 0,
        lastWrite: 0,
        maxGapMs: 0,
        gaps: [],
        earlyRetries: 0,
        deferred: false,
        pacedBytes: 0,
        transportBytes: 0,
        longestReadMs: 0,
        dials: [],
        outageAt: 0,
        outageMs: 0,
        nextEightMiBMs: 0,
        severedAt: 0,
        requests: [],
        milestones: [],
        finished: false,
      });
      let started = 0;
      let last = 0;
      const dial = window.tailshareDial;
      window.tailshareDial = async (options) => {
        if (!started) return dial(options);
        const attempt: DiskStats["dials"][number] = {
          ms: Math.round(performance.now() - started),
          outcome: "connecting",
        };
        stats.dials.push(attempt);
        try {
          const id = await dial(options);
          attempt.outcome = "opened";
          return id;
        } catch (err) {
          attempt.outcome = "failed";
          throw err;
        }
      };
      const io = window.tailshareIO;
      // Hold only one worker read per connection. A reconnect must pass the
      // same slow section of the file again, even though the dial is fast.
      const remainders = new Map<number, Uint8Array>();
      let dataConnection = -1;
      async function pacedRead(id: number) {
        const data = remainders.get(id) ?? (await io("read", id));
        if (!data) return data;
        remainders.delete(id);
        if (
          id !== dataConnection ||
          !stats.outageAt ||
          stats.saved >= stats.outageAt + 2 * 65536
        )
          return data;
        const n = Math.min(data.length, 1024);
        if (n < data.length) remainders.set(id, data.subarray(n));
        await new Promise((resolve) =>
          setTimeout(resolve, (n * 1000) / slowBps),
        );
        stats.pacedBytes += n;
        return data.subarray(0, n);
      }
      // Recent fragments in this incomplete chunk. Bounded to one sample
      // per second and cleared on each successful destination write.
      const recent: { at: number; bytes: number }[] = [];
      window.tailshareIO = async (op, id, bytes) => {
        if (op === "close") remainders.delete(id);
        if (op === "write" && bytes?.[0] === 1) {
          const message = JSON.parse(
            new TextDecoder().decode(bytes.subarray(5)),
          );
          if (message.type === "get") {
            dataConnection = id;
            started ||= performance.now();
            stats.requests.push({
              offset: message.offset,
              saved: stats.saved,
              ms: Math.round(performance.now() - started),
            });
          }
        }
        // Compare waiting for a single worker read with waiting for a full
        // 64 KiB chunk, on the initial download only.
        // Leave the production app's retry path and verification unchanged.
        let deadline: ReturnType<typeof setTimeout> | undefined;
        const since = performance.now();
        const operation =
          slowBps && op === "read" ? pacedRead(id) : io(op, id, bytes);
        const probe =
          earlyRetry && op === "read" && !stats.dials.length && stats.saved > 0;
        let result;
        try {
          result = probe
            ? await Promise.race([
                operation,
                new Promise<never>((_, reject) => {
                  const check = () => {
                    const now = performance.now();
                    const age = now - (earlyRetry === "read" ? since : last);
                    const left = 30_000 - age;
                    if (left > 0) {
                      deadline = setTimeout(check, left);
                      return;
                    }
                    // Keep waiting for a slow but advancing chunk. The app's
                    // normal 120 s deadline still limits the total wait.
                    if (earlyRetry === "adaptive") {
                      const delivered = recent.reduce(
                        (n, s) => n + (now - s.at <= 15_000 ? s.bytes : 0),
                        0,
                      );
                      if (
                        delivered >= minimumKiB * 1024 &&
                        now - recent.at(-1)!.at <= 5000
                      ) {
                        stats.deferred = true;
                        deadline = setTimeout(check, 5000);
                        return;
                      }
                    }
                    stats.earlyRetries++;
                    reject(
                      new DOMException("Experiment: silent read", "AbortError"),
                    );
                  };
                  check();
                }),
              ])
            : await operation;
        } finally {
          if (deadline !== undefined) clearTimeout(deadline);
        }
        if (op === "read" && result && started) {
          if (earlyRetry === "adaptive" && !stats.dials.length) {
            const now = performance.now();
            const previous = recent.at(-1);
            if (
              previous &&
              Math.floor(now / 1000) === Math.floor(previous.at / 1000)
            ) {
              previous.at = now;
              previous.bytes += result.length;
            } else {
              recent.push({ at: now, bytes: result.length });
              if (recent.length > 16) recent.shift();
            }
          }
          stats.longestReadMs = Math.max(
            stats.longestReadMs,
            Math.round(performance.now() - since),
          );
          stats.transportBytes += result.length;
        }
        if (
          op === "read" &&
          severStream &&
          !stats.severedAt &&
          stats.saved >= size * 0.75
        ) {
          stats.severedAt = stats.saved;
          await io("close", id);
          throw new DOMException("Synthetic stream interruption", "AbortError");
        }
        return result;
      };
      window.showSaveFilePicker = async () => {
        const root = await navigator.storage.getDirectory();
        const handle = await root.getFileHandle("received.bin", {
          create: true,
        });
        return {
          async createWritable() {
            const writer = await handle.createWritable();
            return {
              async write(bytes) {
                const t = performance.now();
                await writer.write(new Uint8Array(bytes));
                const now = performance.now();
                stats.writeMs += now - t;
                stats.maxWriteMs = Math.max(stats.maxWriteMs, now - t);
                if (last) {
                  stats.maxGapMs = Math.max(stats.maxGapMs, now - last);
                  if (now - last > 500)
                    stats.gaps.push({
                      after: stats.saved,
                      ms: Math.round(now - last),
                    });
                }
                stats.writes++;
                stats.saved += bytes.length;
                recent.length = 0;
                last = now;
                stats.lastWrite = Math.round(now - started);
                if (stats.saved >= (size * (stats.milestones.length + 1)) / 10)
                  stats.milestones.push({
                    bytes: stats.saved,
                    ms: stats.lastWrite,
                  });
                if (
                  faults &&
                  !stats.outageAt &&
                  stats.saved >= (size * faultPercent) / 100
                ) {
                  stats.outageAt = stats.saved;
                  stats.outageMs = stats.lastWrite;
                  if (!slowBps) await window.interruptRelay();
                }
                // Buffered bytes can keep arriving for several MiB after a
                // WebSocket closes. Measure useful progress beyond that tail.
                if (
                  stats.outageAt &&
                  !stats.nextEightMiBMs &&
                  stats.saved >= stats.outageAt + 8 * 1024 * 1024
                )
                  stats.nextEightMiBMs = stats.lastWrite - stats.outageMs;
              },
              async close() {
                await writer.close();
                stats.finished = true;
              },
              abort: () => writer.abort(),
            };
          },
        };
      };
    },
    options,
  );
}

async function warm(page: Page, url: string, file?: string) {
  await page.goto(url);
  await page.getByLabel("Choose files to share", { exact: true }).setInputFiles(
    file ?? {
      name: "warmup.txt",
      mimeType: "text/plain",
      buffer: Buffer.from("test"),
    },
  );
  await expect(
    page.getByText("Transfer engine ready.", { exact: true }),
  ).toBeVisible();
  await page.evaluate(() => {
    const listen = window.tailshareListen;
    const dial = window.tailshareDial;
    const derpMapURL = location.origin + "/derpmap.json";
    window.tailshareListen = (options) => listen({ ...options, derpMapURL });
    window.tailshareDial = (options) => dial({ ...options, derpMapURL });
  });
}

test("large single file streams to disk over Tailcat with optional interruptions", async ({}, info) => {
  const mode = process.env.TAILSHARE_LARGE;
  test.skip(
    info.project.name !== "mobile-chrome" ||
      !["baseline", "receiver", "sender", "slow"].includes(mode ?? ""),
    "Opt-in loopback test with a desktop sender and mobile receiver.",
  );
  test.setTimeout(30 * 60_000);
  const size = Number(process.env.TAILSHARE_LARGE_BYTES ?? 1_000_000_000);
  expect(
    Number.isSafeInteger(size) && size >= block && size <= 1_000_000_000,
  ).toBe(true);
  const faults = mode !== "baseline";
  const slowBps =
    mode === "slow" ? Number(process.env.TAILSHARE_SLOW_BPS ?? 1536) : 0;
  if (mode === "slow")
    expect(
      Number.isInteger(slowBps) && slowBps >= 640 && slowBps <= 65536,
    ).toBe(true);
  const severStream =
    faults && !slowBps && process.env.TAILSHARE_SINGLE_FAULT !== "1";
  const faultPercent = Number(process.env.TAILSHARE_FAULT_PERCENT ?? 25);
  expect(
    Number.isInteger(faultPercent) &&
      faultPercent > 0 &&
      faultPercent <= (severStream ? 50 : 95),
  ).toBe(true);
  const outageSeconds = Number(process.env.TAILSHARE_OUTAGE_SECONDS ?? 8);
  expect(
    Number.isInteger(outageSeconds) &&
      outageSeconds >= 1 &&
      outageSeconds <= 120,
  ).toBe(true);
  const earlyRetry = process.env.TAILSHARE_EARLY_RETRY;
  const minimumKiB = Number(process.env.TAILSHARE_MIN_PROGRESS_KIB ?? 10);
  expect(
    Number.isInteger(minimumKiB) && minimumKiB > 0 && minimumKiB <= 64,
  ).toBe(true);
  if (
    earlyRetry !== undefined &&
    earlyRetry !== "read" &&
    earlyRetry !== "chunk" &&
    earlyRetry !== "adaptive"
  )
    throw new Error(
      "Choose read, chunk or adaptive for TAILSHARE_EARLY_RETRY.",
    );
  const file = info.outputPath("fixture.bin");
  const relay = spawn(
    "go",
    ["run", "-mod=readonly", "../tests/e2e/relay/main.go"],
    {
      cwd: "transport",
      env: { ...process.env, TAILSHARE_OUTAGE_SECONDS: String(outageSeconds) },
      stdio: ["pipe", "pipe", "inherit"],
    },
  );
  relay.on("error", (error) => relay.stdout.destroy(error));
  const lines = createInterface({ input: relay.stdout })[
    Symbol.asyncIterator
  ]();
  let interrupted = 0;
  let timer: ReturnType<typeof setInterval> | undefined;
  let senderContext: BrowserContext | undefined,
    receiverContext: BrowserContext | undefined;
  try {
    const ready = await lines.next();
    if (ready.done) throw new Error("The local Go test relay did not start.");
    const [a, b, spki] = JSON.parse(ready.value) as string[];
    // Trust only the local Go test server certificate in these disposable profiles.
    const args = ["--ignore-certificate-errors-spki-list=" + spki];
    senderContext = await chromium.launchPersistentContext("", {
      ...devices["Desktop Chrome"],
      userAgent: undefined,
      args,
    });
    receiverContext = await chromium.launchPersistentContext("", {
      ...devices["Pixel 7"],
      args,
    });
    const sender = await senderContext.newPage();
    const receiver = await receiverContext.newPage();
    for (const [context, origin] of [
      [senderContext, a],
      [receiverContext, b],
    ] as const) {
      await context.route("**/*", (route) =>
        new URL(route.request().url()).origin === origin
          ? route.continue()
          : route.abort(),
      );
    }
    const hashes = await makeSource(file, size);
    await Promise.all([warm(sender, a, file), warm(receiver, b)]);
    expect(await sender.evaluate(() => navigator.userAgent)).not.toMatch(
      /Android|Mobile/,
    );
    expect(await receiver.evaluate(() => navigator.userAgent)).toContain(
      "Android",
    );
    await sender.evaluate(() => {
      const io = window.tailshareIO;
      window.prefixChecks = [];
      let checking = 0;
      window.tailshareIO = (op, id, bytes) => {
        if (op === "write" && bytes?.[0] === 1) {
          const message = JSON.parse(
            new TextDecoder().decode(bytes.subarray(5)),
          );
          if (message.type === "checking") checking ||= performance.now();
          if (message.type === "start" && checking) {
            window.prefixChecks.push({
              offset: message.offset,
              ms: Math.round(performance.now() - checking),
            });
            checking = 0;
          }
        }
        return io(op, id, bytes);
      };
    });
    await receiver.exposeFunction("interruptRelay", async () => {
      relay.stdin.write(mode + "\n");
      const response = (await lines.next()).value!;
      interrupted = Number(response.split(" ")[1]);
      console.log("Interrupted relay sockets", interrupted);
    });
    await installWriter(receiver, {
      size,
      faults,
      earlyRetry,
      severStream,
      slowBps,
      faultPercent,
      minimumKiB,
    });
    await sender.getByLabel("Link & key expiry").selectOption("uses");
    await sender
      .getByRole("button", { name: "Create share link", exact: true })
      .click();
    const link = await sender
      .getByLabel("Private share link", { exact: true })
      .inputValue({ timeout: 40_000 });
    await receiver
      .getByRole("button", { name: "Receive files", exact: true })
      .click();
    await receiver
      .getByLabel("Share link or key")
      .fill(new URL(link).hash.slice(1));
    await receiver
      .getByRole("button", { name: "Connect to sender", exact: true })
      .click();
    const button = receiver.getByRole("button", {
      name: "Download fixture.bin",
      exact: true,
    });
    await expect(button).toBeVisible({ timeout: 60_000 });
    const start = performance.now();
    async function sample() {
      const {
        saved,
        lastWrite,
        requests,
        dials,
        earlyRetries,
        transportBytes,
        longestReadMs,
      } = await receiver.evaluate(() => window.diskStats);
      console.log(
        JSON.stringify({
          ms: Math.round(performance.now() - start),
          saved,
          lastWrite,
          requests: requests.length,
          earlyRetries,
          transportBytes,
          longestReadMs,
          dials: dials.length,
          latestDial: dials.at(-1)?.outcome,
        }),
      );
    }
    timer = setInterval(() => void sample().catch(() => {}), 10_000);
    await button.click();
    await receiver.waitForFunction(
      () =>
        window.diskStats.finished || document.querySelector('[role="alert"]'),
      undefined,
      { timeout: 27 * 60_000 },
    );
    const seconds = (performance.now() - start) / 1000;
    clearInterval(timer);
    const stats = await receiver.evaluate(() => window.diskStats);
    const checks = await sender.evaluate(() => window.prefixChecks);
    const result = {
      mode,
      severStream,
      outageSeconds: faults && !slowBps ? outageSeconds : 0,
      slowBps,
      minimumKiB: earlyRetry === "adaptive" ? minimumKiB : undefined,
      earlyRetry: earlyRetry ?? "off",
      seconds,
      ...stats,
      checks,
    };
    console.log(JSON.stringify(result));
    await writeFile(
      info.outputPath("large-file.json"),
      JSON.stringify(result, null, 2),
    );
    expect(stats.finished).toBe(true);
    expect(stats.saved).toBe(size);
    expect(stats.requests[0].offset).toBe(0);
    for (const { offset, saved } of stats.requests) expect(offset).toBe(saved);
    if (faults) {
      if (slowBps) expect(stats.pacedBytes).toBeGreaterThanOrEqual(65536);
      else expect(interrupted).toBeGreaterThan(0);
      if (size >= stats.outageAt + 8 * 1024 * 1024)
        expect(stats.nextEightMiBMs).toBeGreaterThan(0);
    }
    if (severStream) {
      expect(stats.severedAt).toBeGreaterThanOrEqual(size * 0.75);
      expect(checks.some((check) => check.offset >= stats.severedAt)).toBe(
        true,
      );
    }
    if (!faults) expect(stats.dials).toHaveLength(0);
    if (stats.earlyRetries) {
      expect(stats.earlyRetries).toBe(1);
      expect(stats.requests.length).toBeGreaterThan(1);
      expect(stats.requests[1].offset).toBeGreaterThanOrEqual(stats.outageAt);
      expect(stats.requests[1].offset).toBeLessThan(stats.severedAt || size);
    }
    await expect(sender.getByText("1 / 1", { exact: true })).toBeVisible();
    await expect(
      receiver.getByText("File verified.", { exact: false }),
    ).toBeVisible();
    // Independent readback after the writer commits, outside the timing window.
    const output = await receiver.evaluate(async (block) => {
      const root = await navigator.storage.getDirectory();
      const file = await (await root.getFileHandle("received.bin")).getFile();
      const hashes: string[] = [];
      for (let i = 0; i < file.size; i += block) {
        const data = await file.slice(i, i + block).arrayBuffer();
        const digest = new Uint8Array(
          await crypto.subtle.digest("SHA-256", data),
        );
        hashes.push(
          Array.from(digest, (n) => n.toString(16).padStart(2, "0")).join(""),
        );
      }
      return hashes;
    }, block);
    expect(output).toEqual(hashes);
    await writeFile(
      info.outputPath("large-file.json"),
      JSON.stringify({ ...result, verified: true }, null, 2),
    );
  } finally {
    clearInterval(timer);
    relay.stdin.end();
    await Promise.all([
      senderContext?.close(),
      receiverContext?.close(),
      rm(file, { force: true }),
    ]);
  }
});
