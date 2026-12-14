import { test, expect, type Page } from "@playwright/test";
import { mkdir, readFile } from "node:fs/promises";

declare global {
  interface Window {
    recoveryTest: {
      online: boolean;
      requests: { id: string; offset: number }[];
      finish(): void;
    };
  }
}

async function syntheticShare(page: Page) {
  await page.goto("/");
  // Warm the actual worker through the ordinary selection flow, then replace
  // only the I/O bridge. No test hooks or fake peers are shipped in the app.
  await page
    .getByLabel("Choose files to share", { exact: true })
    .setInputFiles({
      name: "warmup.txt",
      mimeType: "text/plain",
      buffer: Buffer.from("test"),
    });
  await expect(
    page.getByText("Transfer engine ready.", { exact: true }),
  ).toBeVisible();
  await page.evaluate(() => {
    Object.defineProperty(window, "showSaveFilePicker", {
      value: undefined,
      configurable: true,
    });
    const chunk = 64 * 1024;
    const contents = [
      new Uint8Array(chunk * 3 + 19).map((_, i) => i % 251),
      new Uint8Array([83, 97, 102, 101]),
    ];
    const entries = contents.map((data, i) => ({
      id: String(i),
      path: i ? "second.txt" : "a-long-synthetic-recording-for-resumption.bin",
      size: data.length,
      kind: "file",
      modified: 1,
    }));
    type Peer = {
      queue: (Uint8Array | null)[];
      read?: (v: Uint8Array | null) => void;
      closed: boolean;
    };
    const peers = new Map<number, Peer>();
    let next = 0;
    const push = (peer: Peer, data: Uint8Array | null) => {
      if (peer.read) {
        const resolve = peer.read;
        peer.read = undefined;
        resolve(data);
      } else peer.queue.push(data);
    };
    const frame = (peer: Peer, type: number, data: Uint8Array) => {
      const bytes = new Uint8Array(5 + data.length);
      bytes[0] = type;
      new DataView(bytes.buffer).setUint32(1, data.length);
      bytes.set(data, 5);
      for (let i = 0; i < bytes.length; i += chunk)
        push(peer, bytes.slice(i, i + chunk));
    };
    const json = (peer: Peer, message: unknown) =>
      frame(peer, 1, new TextEncoder().encode(JSON.stringify(message)));
    const end = async (peer: Peer, id: string, data: Uint8Array) => {
      const hash = new Uint8Array(
        await crypto.subtle.digest("SHA-256", new Uint8Array(data)),
      );
      json(peer, {
        type: "end",
        id,
        sha256: [...hash].map((n) => n.toString(16).padStart(2, "0")).join(""),
      });
    };
    let finish = () => {};
    window.recoveryTest = {
      online: true,
      requests: [],
      finish: () => finish(),
    };
    window.tailshareDial = async () => {
      if (!window.recoveryTest.online)
        throw new DOMException("The process was aborted", "AbortError");
      const id = ++next;
      peers.set(id, { queue: [], closed: false });
      return id;
    };
    window.tailshareIO = async (op, id, data) => {
      const peer = peers.get(id)!;
      if (op === "close") {
        peer.closed = true;
        push(peer, null);
        return null;
      }
      if (op === "read") {
        if (peer.queue.length) return peer.queue.shift()!;
        if (peer.closed) return null;
        return new Promise((resolve) => {
          peer.read = resolve;
        });
      }
      const message = JSON.parse(new TextDecoder().decode(data!.subarray(5)));
      if (message.type === "hello")
        json(peer, {
          type: "manifest",
          version: 1,
          entries,
          expiresAt: null,
          resumeToken: "a".repeat(64),
        });
      if (message.type === "bye") json(peer, { type: "bye" });
      if (message.type === "get") {
        const content = contents[Number(message.id)];
        window.recoveryTest.requests.push({
          id: message.id,
          offset: message.offset,
        });
        const send = async () => {
          json(peer, {
            type: "start",
            id: message.id,
            size: content.length,
            offset: message.offset,
          });
          for (
            let offset = message.offset;
            offset < content.length;
            offset += chunk
          ) {
            frame(peer, 2, content.slice(offset, offset + chunk));
            if (id === 1) {
              window.recoveryTest.online = false;
              peer.closed = true;
              push(peer, null);
              return;
            }
          }
          await end(peer, message.id, content);
        };
        if (message.offset) {
          json(peer, {
            type: "checking",
            id: message.id,
            offset: message.offset,
          });
          finish = () => {
            void send();
          };
        } else await send();
      }
      return null;
    };
  });
  await page
    .getByRole("button", { name: "Receive files", exact: true })
    .click();
  const key = new URLSearchParams({
    share: "tc" + "a".repeat(100),
    key: "b".repeat(64),
  }).toString();
  await page.getByLabel("Share link or key").fill(key);
  await page.getByRole("button", { name: "Connect to sender" }).click();
  await expect(
    page.getByRole("button", { name: "Download separately" }),
  ).toBeVisible();
}

test("receiver retains bytes through an outage, retries on demand, and finishes a separate-file batch", async ({
  page,
}, info) => {
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  const relays: string[] = [];
  await page.route(
    /https:\/\/(?:tailcat\.dev|tc\d+[a-z]?\.ipn\.dev)\//,
    (route) => {
      relays.push(route.request().url());
      return route.abort();
    },
  );
  if (info.project.name === "chromium")
    await page.setViewportSize({ width: 1440, height: 1000 });
  await syntheticShare(page);
  const downloads: Promise<Buffer>[] = [];
  page.on("download", (download) =>
    downloads.push(download.path().then((path) => readFile(path!))),
  );
  await page.getByRole("button", { name: "Download separately" }).click();
  const bar = page.getByRole("progressbar", {
    name: "Download progress",
    exact: true,
  });
  await expect(
    page.getByRole("status").filter({ hasText: "Connection interrupted" }),
  ).toBeVisible();
  await expect(bar).toHaveAttribute("value", "65536");
  for (let attempt = 2; attempt <= 4; attempt++) {
    await page.getByRole("button", { name: "Retry now", exact: true }).click();
    await expect(
      page.getByRole("status").filter({
        hasText: attempt < 4 ? `attempt ${attempt}` : "Waiting for the sender",
      }),
    ).toBeVisible();
  }
  expect(downloads).toHaveLength(0);
  if (["chromium", "mobile-chrome"].includes(info.project.name)) {
    await mkdir(".impeccable/review", { recursive: true });
    await page.screenshot({
      path: `.impeccable/review/recovery-waiting-${info.project.name}.png`,
      fullPage: true,
    });
  }
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  await page.evaluate(() => {
    window.recoveryTest.online = true;
  });
  await page.getByRole("button", { name: "Retry now", exact: true }).click();
  await expect(
    page
      .getByRole("status")
      .filter({ hasText: "Checking the received portion" }),
  ).toBeVisible();
  await expect(bar).toHaveAttribute("value", "65536");
  await page.evaluate(() => window.recoveryTest.finish());
  await expect(
    page.getByText("Files verified.", { exact: false }),
  ).toBeVisible();
  await expect.poll(() => downloads.length).toBe(2);
  const [first, second] = await Promise.all(downloads);
  expect(first).toEqual(
    Buffer.from(new Uint8Array(64 * 1024 * 3 + 19).map((_, i) => i % 251)),
  );
  expect(second.toString()).toBe("Safe");
  expect(await page.evaluate(() => window.recoveryTest.requests)).toEqual([
    { id: "0", offset: 0 },
    { id: "0", offset: 65536 },
    { id: "1", offset: 0 },
  ]);
  await expect(page.getByRole("button", { name: "Retry now" })).toHaveCount(0);
  expect(errors).toEqual([]);
  expect(relays).toEqual([]);
});

test("receiver can cancel while waiting without saving a partial download", async ({
  page,
}) => {
  await syntheticShare(page);
  const downloads: string[] = [];
  page.on("download", (d) => downloads.push(d.suggestedFilename()));
  await page.getByRole("button", { name: "Download separately" }).click();
  await expect(
    page.getByRole("button", { name: "Retry now", exact: true }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Cancel", exact: true }).click();
  await expect(
    page.getByRole("button", { name: "Connect to sender" }),
  ).toBeVisible();
  expect(downloads).toEqual([]);
  await expect(
    page.getByRole("progressbar", { name: "Download progress" }),
  ).toHaveCount(0);
});

test("real Tailcat WASM resumes a severed connection without spending another share use", async ({
  browser,
  page,
}, info) => {
  test.skip(
    process.env.TAILSHARE_NETWORK !== "1",
    "Opt-in synthetic public-relay test.",
  );
  test.skip(
    !["chromium", "mobile-chrome"].includes(info.project.name),
    "Desktop Chrome sender and desktop/Android Chrome receivers.",
  );
  const senderContext = await browser.newContext();
  const sender = await senderContext.newPage();
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  sender.on("pageerror", (e) => errors.push(e.message));
  const payload = Buffer.alloc(1024 * 1024, 73);
  try {
    await sender.goto("/");
    await sender
      .getByLabel("Choose files to share", { exact: true })
      .setInputFiles([
        {
          name: "synthetic-large.bin",
          mimeType: "application/octet-stream",
          buffer: payload,
        },
        {
          name: "synthetic-next.txt",
          mimeType: "text/plain",
          buffer: Buffer.from("After reconnect"),
        },
      ]);
    await sender.getByLabel("Link & key expiry").selectOption("uses");
    await sender
      .getByRole("button", { name: "Create share link", exact: true })
      .click();
    const input = sender.getByLabel("Private share link", { exact: true });
    await expect(input).toBeVisible({ timeout: 60_000 });
    const link = await input.inputValue();
    await page.addInitScript(() =>
      Object.defineProperty(window, "showSaveFilePicker", {
        value: undefined,
        configurable: true,
      }),
    );
    await page.goto(link);
    await expect(
      page.getByRole("dialog", { name: "Download this share?" }),
    ).toBeVisible({ timeout: 60_000 });
    await page
      .getByRole("button", { name: "Browse first", exact: true })
      .click();
    await page.evaluate(() => {
      const io = window.tailshareIO;
      let read = 0,
        dropped = false;
      window.tailshareIO = async (op, id, data) => {
        const result = await io(op, id, data);
        if (op === "read" && result && !dropped) {
          read += result.length;
          if (read > 160 * 1024) {
            dropped = true;
            await io("close", id);
            throw new DOMException(
              "Synthetic dropped connection",
              "AbortError",
            );
          }
        }
        return result;
      };
    });
    const downloads: Promise<Buffer>[] = [];
    page.on("download", (d) =>
      downloads.push(d.path().then((path) => readFile(path!))),
    );
    await page
      .getByRole("button", { name: "Download separately", exact: true })
      .click();
    await expect(
      page.getByRole("button", { name: "Retry now", exact: true }),
    ).toBeVisible({ timeout: 30_000 });
    await expect(
      page.getByText("Files verified.", { exact: false }),
    ).toBeVisible({ timeout: 60_000 });
    await expect.poll(() => downloads.length).toBe(2);
    const [first, second] = await Promise.all(downloads);
    expect(first).toEqual(payload);
    expect(second.toString()).toBe("After reconnect");
    const activity = sender.getByRole("region", {
      name: "Uploads",
      exact: true,
    });
    await expect(
      activity.getByRole("listitem").filter({ hasText: "Resumed" }),
    ).toHaveCount(1);
    await expect(
      activity.getByText("Recipient 2", { exact: false }),
    ).toHaveCount(0);
    await expect(sender.getByText("1 / 1", { exact: true })).toBeVisible();
    expect(errors).toEqual([]);
    await page.getByRole("button", { name: "Disconnect", exact: true }).click();
  } finally {
    page.on("dialog", (dialog) => dialog.accept());
    await page.goto("about:blank");
    await senderContext.close();
  }
});
