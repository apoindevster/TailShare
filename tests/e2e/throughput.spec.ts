import {
  devices,
  expect,
  test,
  type Download,
  type Page,
} from "@playwright/test";
import { readFile, writeFile } from "node:fs/promises";
import { unzipSync, zipSync } from "fflate";
import { localStream } from "./local-stream";

const MiB = 1024 * 1024;

// Even a failed timing run should not retain an invitation in a trace.
test.use({ trace: "off", screenshot: "off", video: "off" });

declare global {
  interface Window {
    throughputStats: {
      last: number;
      started: number;
      longestGap: number;
      reads: number;
      dials: number;
      bytes: number;
      checkpoints: number[];
    };
  }
}

// Keep a single share alive to distinguish variation across requests from
// variation across new connections. Do not record addresses or file contents.
test("browser throughput across repeated downloads, ZIPs and two recipients", async ({
  browser,
  page,
}, info) => {
  const mode = process.env.TAILSHARE_THROUGHPUT;
  test.skip(
    mode !== "1" && mode !== "local" && mode !== "sustained",
    "Opt-in measurements.",
  );
  test.setTimeout(600_000);
  const local = mode === "local";
  const channel = crypto.randomUUID();
  // Playwright inherits the project's receiver profile in new contexts.
  // Use the host browser's native UA and desktop input on the sending side.
  // Only the BroadcastChannel control requires both tabs in the same context.
  const source = local
    ? page.context()
    : await browser.newContext({
        ...devices["Desktop Chrome"],
        userAgent: undefined,
      });
  const sender = await source.newPage();
  if (local) await sender.setViewportSize({ width: 1280, height: 800 });
  const large = Buffer.alloc((mode === "sustained" ? 16 : 4) * MiB, 73);
  const items = Object.fromEntries(
    Array.from({ length: 16 }, (_, i) => [
      `part-${i}.bin`,
      Buffer.alloc(16 * 1024, i),
    ]),
  );
  // Both choices use stored (uncompressed) ZIP entries with identical bytes.
  const packed = Buffer.from(zipSync(items, { level: 0 }));
  const records: object[] = [];
  async function connect(client: Page, link: string) {
    await client.addInitScript(() => {
      Object.defineProperty(window, "showSaveFilePicker", {
        value: undefined,
        configurable: true,
      });
    });
    // Warm the transport before connecting so the very first pending read
    // is measured too. Only the sender ever opens a share.
    await client.goto("/");
    await client
      .getByLabel("Choose files to share", { exact: true })
      .setInputFiles({
        name: "warmup.txt",
        mimeType: "text/plain",
        buffer: Buffer.from("synthetic"),
      });
    await expect(
      client.getByText("Transfer engine ready.", { exact: true }),
    ).toBeVisible();
    if (local) await localStream(client, channel);
    await client.evaluate(() => {
      const io = window.tailshareIO,
        dial = window.tailshareDial;
      // Record the gaps between successive receiver reads, including the delay
      // from the get request to the first response. Idle time is excluded.
      const stats = (window.throughputStats = {
        last: 0,
        started: 0,
        longestGap: 0,
        reads: 0,
        dials: 0,
        bytes: 0,
        checkpoints: [] as number[],
      });
      window.tailshareDial = (options) => {
        stats.dials++;
        return dial(options);
      };
      window.tailshareIO = async (op, id, data) => {
        if (op === "write" && !stats.started)
          stats.started = stats.last = performance.now();
        const bytes = await io(op, id, data);
        if (op === "read" && stats.started && bytes?.length) {
          const now = performance.now();
          stats.longestGap = Math.max(stats.longestGap, now - stats.last);
          stats.last = now;
          stats.reads++;
          stats.bytes += bytes.length;
          if (stats.bytes >= (stats.checkpoints.length + 1) * 1048576)
            stats.checkpoints.push(Math.round(now - stats.started));
        }
        return bytes;
      };
    });
    await client
      .getByRole("button", { name: "Receive files", exact: true })
      .click();
    await client
      .getByLabel("Share link or key")
      .fill(new URL(link).hash.slice(1));
    await client
      .getByRole("button", { name: "Connect to sender", exact: true })
      .click();
    await expect(
      client.getByRole("button", { name: "Download large.bin", exact: true }),
    ).toBeVisible({ timeout: 65_000 });
  }
  async function receive(
    client: Page,
    label: string,
    button = "Download large.bin",
  ) {
    await client.evaluate(() => {
      Object.assign(window.throughputStats, {
        last: 0,
        started: 0,
        longestGap: 0,
        reads: 0,
        dials: 0,
        bytes: 0,
        checkpoints: [],
      });
    });
    const separate = button === "Download separately";
    const pending: Download[] = [];
    const count = separate ? Object.keys(items).length : 1;
    const start = performance.now();
    const sample = async () => {
      const [incoming, outgoing] = await Promise.all([
        client.evaluate(() => {
          const { last, dials, reads } = window.throughputStats;
          return {
            received: document.querySelector("progress")?.value,
            sinceReadMs: last ? Math.round(performance.now() - last) : null,
            dials,
            reads,
          };
        }),
        sender.evaluate(() =>
          Array.from(
            document.querySelectorAll<HTMLProgressElement>(
              ".is-sending progress",
            ),
            (bar) => bar.value,
          ),
        ),
      ]);
      const observation = {
        label,
        elapsedMs: Math.round(performance.now() - start),
        ...incoming,
        senderProgress: outgoing,
        downloads: pending.length,
      };
      records.push(observation);
      console.log(JSON.stringify(observation));
    };
    // Allow the application's 120 s idle timeout and reconnect to run before
    // timing out the test itself. Save timings even when a download stalls.
    const timer = setInterval(() => void sample().catch(() => {}), 10_000);
    try {
      await Promise.all([
        client.waitForEvent("download", {
          timeout: 240_000,
          predicate: (download) => pending.push(download) === count,
        }),
        client.getByRole("button", { name: button, exact: true }).click(),
      ]);
    } catch (error) {
      await sample().catch(() => {});
      throw error;
    } finally {
      clearInterval(timer);
    }
    const paths = await Promise.all(
      pending.map(async (download) => (await download.path())!),
    );
    const seconds = (performance.now() - start) / 1000;
    const counts = await client.evaluate(() => {
      const { longestGap, reads, checkpoints, dials } = window.throughputStats;
      return {
        maxReadGapMs: Math.round(longestGap),
        reconnectAttempts: dials,
        reads,
        cumulativeMiBMs: checkpoints,
      };
    });
    const single = button === "Download large.bin";
    if (single) {
      expect((await readFile(paths[0])).equals(large)).toBe(true);
      expect(counts.cumulativeMiBMs.length).toBeGreaterThanOrEqual(
        large.length / MiB,
      );
    } else {
      const entries = separate
        ? Object.fromEntries(
            await Promise.all(
              paths.map(async (path, i) => [
                pending[i].suggestedFilename(),
                await readFile(path),
              ]),
            ),
          )
        : unzipSync(await readFile(paths[0]));
      expect(Object.keys(entries).sort()).toEqual(Object.keys(items).sort());
      for (const [name, bytes] of Object.entries(items))
        expect(bytes.equals(entries[name])).toBe(true);
    }
    const row = {
      transport: local ? "local" : "Tailcat",
      label,
      seconds: +seconds.toFixed(3),
      mibPerSecond: +((single ? large.length / MiB : 0.25) / seconds).toFixed(
        3,
      ),
      ...counts,
    };
    records.push(row);
    console.log(JSON.stringify(row));
  }
  try {
    await sender.goto("/");
    if (!local) {
      expect(await sender.evaluate(() => navigator.userAgent)).not.toMatch(
        /Android|Mobile/,
      );
      expect(await sender.evaluate(() => navigator.maxTouchPoints)).toBe(0);
    }
    const files = { "large.bin": large, "packed.zip": packed, ...items };
    await sender
      .getByLabel("Choose files to share", { exact: true })
      .setInputFiles(
        Object.entries(files).map(([name, buffer]) => ({
          name,
          buffer,
          mimeType: "application/octet-stream",
        })),
      );
    if (local) await localStream(sender, channel);
    await sender
      .getByRole("button", { name: "Create share link", exact: true })
      .click();
    const link = await sender
      .getByLabel("Private share link", { exact: true })
      .inputValue({ timeout: 65_000 });
    await connect(page, link);
    if (mode === "sustained") {
      await receive(page, "16 MiB");
      await sender
        .getByRole("button", { name: "Stop sharing", exact: true })
        .click();
      return;
    }
    for (let i = 1; i <= 3; i++) await receive(page, `solo ${i}`);
    for (const name of Object.keys(items))
      await page.getByLabel(`Select ${name}`, { exact: true }).check();
    await receive(page, "prebuilt ZIP", "Download packed.zip");
    // In a near-instant local burst only six download events reached the test.
    // Check all separate downloads over real Tailcat connections.
    if (!local) await receive(page, "separate files", "Download separately");
    await receive(page, "receiver ZIP", "ZIP selected files");
    if (!local) {
      const peer = await browser.newContext({
        ...info.project.use,
        acceptDownloads: true,
      });
      try {
        const second = await peer.newPage();
        await connect(second, link);
        await Promise.all([
          receive(page, "concurrent A"),
          receive(second, "concurrent B"),
        ]);
      } finally {
        await peer.close();
      }
    }
    await sender
      .getByRole("button", { name: "Stop sharing", exact: true })
      .click();
  } finally {
    if (local) await sender.close();
    else await source.close();
    await writeFile(
      info.outputPath("throughput.json"),
      JSON.stringify(records, null, 2),
    );
  }
});
