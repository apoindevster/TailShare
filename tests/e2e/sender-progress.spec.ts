import { test, expect, type Page } from "@playwright/test";

declare global {
  interface Window {
    uploadTest: {
      connect(expiryUpdates?: boolean): Promise<number>;
      expiry(id: number): number | null | undefined;
      request(id: number, index: number): void;
      finish(id: number): void;
      drop(id: number): void;
    };
  }
}

// Test-only transport substitute: exercise the production ShareHost and UI with
// real framed requests, deterministic backpressure, and no public relay traffic.
async function installRecipients(page: Page) {
  await expect(
    page.getByText("Transfer engine ready.", { exact: true }),
  ).toBeVisible();
  await page.evaluate(() => {
    type Peer = {
      queue: Uint8Array[];
      read?: (data: Uint8Array | null) => void;
      release?: () => void;
      ready: () => void;
      entries: { id: string }[];
      closed: boolean;
      flowing: boolean;
      writes: number;
      expiresAt?: number | null;
    };
    const peers = new Map<number, Peer>();
    let accept!: (id: number) => void;
    let next = 0;
    const enqueue = (peer: Peer, message: unknown) => {
      const json = new TextEncoder().encode(JSON.stringify(message));
      const frame = new Uint8Array(5 + json.length);
      frame[0] = 1;
      new DataView(frame.buffer).setUint32(1, json.length);
      frame.set(json, 5);
      if (peer.read) {
        const read = peer.read;
        peer.read = undefined;
        read(frame);
      } else peer.queue.push(frame);
    };
    const drop = (id: number) => {
      const peer = peers.get(id)!;
      peer.closed = true;
      peer.read?.(null);
      peer.read = undefined;
      peer.release?.();
    };
    window.tailshareListen = async ({ onConnection }) => {
      accept = onConnection;
      return { id: 1, addr: "tc" + "a".repeat(100) };
    };
    window.tailshareStop = () => {
      for (const id of peers.keys()) drop(id);
    };
    window.tailshareIO = async (op, id, data) => {
      const peer = peers.get(id)!;
      if (op === "close") {
        drop(id);
        return null;
      }
      if (peer.closed) throw new Error("Synthetic recipient disconnected");
      if (op === "read")
        return (
          peer.queue.shift() ??
          new Promise((resolve) => {
            peer.read = resolve;
          })
        );
      if (data![0] === 2) {
        if (++peer.writes > 1 && !peer.flowing)
          await new Promise<void>((resolve) => {
            peer.release = resolve;
          });
        if (peer.closed) throw new Error("Synthetic recipient disconnected");
      } else {
        const message = JSON.parse(new TextDecoder().decode(data!.subarray(5)));
        if (message.type === "manifest") {
          peer.entries = message.entries;
          peer.expiresAt = message.expiresAt;
          peer.ready();
        }
        if (message.type === "expiry") peer.expiresAt = message.expiresAt;
      }
      return null;
    };
    window.uploadTest = {
      async connect(expiryUpdates = false) {
        const id = ++next;
        let ready!: () => void;
        const promise = new Promise<void>((resolve) => {
          ready = resolve;
        });
        const peer: Peer = {
          queue: [],
          ready,
          entries: [],
          closed: false,
          flowing: false,
          writes: 0,
        };
        peers.set(id, peer);
        const link =
          document.querySelector<HTMLInputElement>("#invite-link")!.value;
        const token = new URLSearchParams(new URL(link).hash.slice(1)).get(
          "key",
        );
        enqueue(peer, { type: "hello", version: 1, token, expiryUpdates });
        accept(id);
        await promise;
        return id;
      },
      expiry(id) {
        return peers.get(id)?.expiresAt;
      },
      request(id, index) {
        const peer = peers.get(id)!;
        peer.writes = 0;
        peer.flowing = false;
        enqueue(peer, { type: "get", id: peer.entries[index].id });
      },
      finish(id) {
        const peer = peers.get(id)!;
        peer.flowing = true;
        peer.release?.();
      },
      drop,
    };
  });
}

test("sender shows concurrent progress, bounded history, interruptions, and a clean new session", async ({
  page,
}, info) => {
  if (info.project.name === "chromium")
    await page.setViewportSize({ width: 1440, height: 1000 });
  const errors: string[] = [];
  const relayRequests: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.route(
    /https:\/\/(?:tailcat\.dev|tc\d+[a-z]?\.ipn\.dev)\//,
    (route) => {
      relayRequests.push(route.request().url());
      return route.abort();
    },
  );
  await page.goto("/");
  await page
    .getByLabel("Choose files to share", { exact: true })
    .setInputFiles([
      {
        name: "a-synthetic-neon-recording-with-a-long-name.bin",
        mimeType: "application/octet-stream",
        buffer: Buffer.alloc(128 * 1024, 17),
      },
      {
        name: "b-synthetic-empty.txt",
        mimeType: "text/plain",
        buffer: Buffer.alloc(0),
      },
    ]);
  await installRecipients(page);
  const create = page.getByRole("button", {
    name: "Create share link",
    exact: true,
  });
  await create.click();
  const activity = page.getByRole("region", { name: "Uploads", exact: true });
  await expect(activity).toContainText("Waiting for a recipient to download");
  await page.evaluate(async () => {
    const one = await window.uploadTest.connect();
    const two = await window.uploadTest.connect();
    window.uploadTest.request(one, 0);
    window.uploadTest.request(two, 0);
  });
  const uploads = activity.getByRole("listitem");
  await expect(uploads).toHaveCount(2);
  await expect(activity.getByRole("status")).toHaveText("2 active");
  for (const bar of await activity.getByRole("progressbar").all()) {
    await expect(bar).toHaveAttribute("value", "65536");
    await expect(bar).toHaveAttribute("max", "131072");
  }
  await expect(page.locator(".session-stats")).toContainText("128 KB");
  const capture = async (state: string) => {
    if (
      info.project.name === "chromium" ||
      info.project.name === "mobile-safari"
    ) {
      await page.evaluate(async () => {
        await document.fonts.ready;
        window.scrollTo(0, 0);
      });
      await page.screenshot({
        path: `.impeccable/review/sender-${state}-${info.project.name}.png`,
        fullPage: true,
        mask: [page.getByLabel("Private share link", { exact: true })],
      });
    }
  };
  await capture("active");
  await page.evaluate(() => window.uploadTest.finish(1));
  await expect(uploads.filter({ hasText: "Recipient 1" })).toContainText(
    "Sent",
  );
  await page.evaluate(() => {
    window.uploadTest.request(1, 1);
    window.uploadTest.drop(2);
  });
  await expect(uploads).toHaveCount(3);
  await expect(uploads.filter({ hasText: "Recipient 2" })).toContainText(
    "Interrupted",
  );
  await expect(
    uploads.filter({ hasText: "b-synthetic-empty.txt" }),
  ).toContainText("0 B / 0 B · 100%");
  await expect(activity.getByRole("status")).toHaveText("No active uploads");
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  await page.keyboard.press("Tab");
  await activity.getByRole("list").focus();
  await expect(activity.getByRole("list")).toBeFocused();
  await expect(activity.getByRole("list")).toHaveCSS(
    "outline-color",
    "rgb(255, 173, 112)",
  );
  await expect(activity.getByRole("list")).toHaveCSS("outline-width", "2px");
  await capture("history");

  // Stopping while a write is held retains a terminal row and suppresses late progress.
  await page.evaluate(() => window.uploadTest.request(1, 0));
  await expect(activity.getByRole("status")).toHaveText("1 active");
  await page.getByRole("button", { name: "Stop sharing", exact: true }).click();
  await expect(activity.getByRole("status")).toHaveText("No active uploads");
  await expect(uploads.filter({ hasText: "Interrupted" })).toHaveCount(2);
  await create.click();
  await expect(activity).toContainText("Waiting for a recipient to download");
  await expect(uploads).toHaveCount(0);
  await page.evaluate(async () => {
    const recipient = await window.uploadTest.connect();
    for (let i = 0; i < 25; i++) window.uploadTest.request(recipient, 1);
  });
  await expect(uploads).toHaveCount(20);
  await expect(activity.getByRole("status")).toHaveText("No active uploads");
  const list = activity.getByRole("list");
  expect(
    await list.evaluate(
      (element) => element.scrollHeight > element.clientHeight,
    ),
  ).toBe(true);
  await page.keyboard.press("Tab");
  await list.focus();
  await page.keyboard.press("End");
  await expect
    .poll(() => list.evaluate((element) => element.scrollTop))
    .toBeGreaterThan(0);
  await expect(list).toHaveCSS("outline-color", "rgb(255, 173, 112)");
  await page.getByRole("button", { name: "Stop sharing", exact: true }).click();
  expect(errors).toEqual([]);
  expect(relayRequests).toEqual([]);
});

test("sender extends a live share during upload, preserves its link, and can remove the deadline", async ({
  page,
}, info) => {
  if (info.project.name === "chromium")
    await page.setViewportSize({ width: 1440, height: 1000 });
  if (info.project.name === "mobile-safari")
    await page.setViewportSize({ width: 390, height: 844 });
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto("/");
  await page
    .getByLabel("Choose files to share", { exact: true })
    .setInputFiles({
      name: "synthetic-neon-recording.bin",
      mimeType: "application/octet-stream",
      buffer: Buffer.alloc(256 * 1024, 17),
    });
  await installRecipients(page);
  await page.getByLabel("Link & key expiry").selectOption("15");
  await page
    .getByRole("button", { name: "Create share link", exact: true })
    .click();
  const link = page.getByLabel("Private share link", { exact: true });
  const original = await link.inputValue();
  const time = page.locator(".expires-at time");
  const deadline = await time.getAttribute("datetime");
  await page.evaluate(async () => {
    const id = await window.uploadTest.connect(true);
    window.uploadTest.request(id, 0);
  });
  const uploads = page.getByRole("region", { name: "Uploads", exact: true });
  await expect(uploads.getByRole("progressbar")).toHaveAttribute(
    "value",
    "65536",
  );
  const extend = page.getByRole("button", {
    name: "Extend share",
    exact: true,
  });
  await expect(extend).toBeEnabled();
  await page.getByLabel("Extend link validity").selectOption("15");
  await page.keyboard.press("Tab");
  await extend.focus();
  await expect(extend).toHaveCSS("outline-width", "2px");
  await page.keyboard.press("Enter");
  await expect(time).toHaveAttribute(
    "datetime",
    new Date(Date.parse(deadline!) + 15 * 60_000).toISOString(),
  );
  await expect(link).toHaveValue(original);
  await expect(
    page.getByText("Validity extended.", { exact: false }),
  ).toBeVisible();
  await expect(uploads.getByRole("status")).toHaveText("1 active");
  if (["chromium", "mobile-safari"].includes(info.project.name)) {
    await page.evaluate(async () => {
      await document.fonts.ready;
      window.scrollTo(0, 0);
    });
    await page.screenshot({
      path: `.impeccable/review/expiry-${info.project.name}.png`,
      fullPage: true,
      animations: "disabled",
      mask: [link],
    });
  }
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  await page.evaluate(() => window.uploadTest.finish(1));
  await expect(uploads.getByRole("listitem")).toContainText("Sent");
  await expect
    .poll(() => page.evaluate(() => window.uploadTest.expiry(1)))
    .toBe(Date.parse(deadline!) + 15 * 60_000);
  await page.getByLabel("Extend link validity").selectOption("never");
  await extend.click();
  await expect(page.getByLabel("Extend link validity")).toHaveCount(0);
  await expect(page.locator(".expires-at")).toContainText("No time limit");
  await expect
    .poll(() => page.evaluate(() => window.uploadTest.expiry(1)))
    .toBeNull();
  await expect(link).toHaveValue(original);
  await page.getByRole("button", { name: "Stop sharing", exact: true }).click();
  await expect(link).toHaveCount(0);
  expect(errors).toEqual([]);
});
