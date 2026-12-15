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
  stalls: number[];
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
    stall: boolean;
    severStream: boolean;
    slowBps: number;
    faultPercent: number;
  },
) {
  await page.evaluate(
    ({ size, faults, stall, severStream, slowBps, faultPercent }) => {
      const stats: DiskStats = (window.diskStats = {
        saved: 0,
        writes: 0,
        writeMs: 0,
        maxWriteMs: 0,
        lastWrite: 0,
        maxGapMs: 0,
        gaps: [],
        stalls: [],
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
        const since = performance.now();
        const result = await (slowBps && op === "read"
          ? pacedRead(id)
          : io(op, id, bytes));
        // Withhold one read on each of two successive streams. The app must
        // replace each silent stream on its own before the read returns.
        if (
          stall &&
          op === "read" &&
          id === dataConnection &&
          stats.stalls.length < 2 &&
          stats.saved >= size * (stats.stalls.length ? 0.75 : 0.25)
        ) {
          stats.stalls.push(Math.round(performance.now() - started));
          await new Promise((resolve) => setTimeout(resolve, 60_000));
        }
        if (op === "read" && result && started) {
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
      !["baseline", "receiver", "sender", "slow", "stall"].includes(mode ?? ""),
    "Opt-in loopback test with a desktop sender and mobile receiver.",
  );
  test.setTimeout(30 * 60_000);
  const size = Number(process.env.TAILSHARE_LARGE_BYTES ?? 1_000_000_000);
  expect(
    Number.isSafeInteger(size) && size >= block && size <= 1_000_000_000,
  ).toBe(true);
  const stall = mode === "stall";
  const faults = mode !== "baseline" && !stall;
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
  if (
    process.env.TAILSHARE_EARLY_RETRY ||
    process.env.TAILSHARE_MIN_PROGRESS_KIB
  )
    throw new Error(
      "The app now handles adaptive recovery. Remove the experimental retry overrides.",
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
      stall,
      severStream,
      slowBps,
      faultPercent,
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
        transportBytes,
        longestReadMs,
      } = await receiver.evaluate(() => window.diskStats);
      console.log(
        JSON.stringify({
          ms: Math.round(performance.now() - start),
          saved,
          lastWrite,
          requests: requests.length,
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
      earlyRetry: "integrated",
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
      if (slowBps) {
        expect(stats.pacedBytes).toBeGreaterThanOrEqual(65536);
        for (const retry of stats.requests.slice(1))
          expect(retry.offset).toBeGreaterThanOrEqual(
            stats.outageAt + 2 * 65536,
          );
      } else expect(interrupted).toBeGreaterThan(0);
      if (size >= stats.outageAt + 8 * 1024 * 1024)
        expect(stats.nextEightMiBMs).toBeGreaterThan(0);
    }
    if (severStream) {
      expect(stats.severedAt).toBeGreaterThanOrEqual(size * 0.75);
      expect(checks.some((check) => check.offset >= stats.severedAt)).toBe(
        true,
      );
    }
    if (stall) {
      expect(stats.stalls).toHaveLength(2);
      expect(stats.dials).toHaveLength(2);
      expect(stats.requests).toHaveLength(3);
      for (const [i, time] of stats.stalls.entries()) {
        const delay = stats.dials[i].ms - time;
        expect(delay).toBeGreaterThanOrEqual(29_000);
        expect(delay).toBeLessThan(45_000);
        expect(checks[i].offset).toBe(stats.requests[i + 1].offset);
      }
    } else if (!faults) expect(stats.dials).toHaveLength(0);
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
