// Go supplies only disposable fixture credentials through stdin.
import { chromium, devices } from "playwright";
import { unzipSync } from "fflate";
import { readFile, writeFile, rm } from "node:fs/promises";
import { join } from "node:path";
import assert from "node:assert/strict";
import { text } from "node:stream/consumers";
import { randomBytes } from "node:crypto";
const [origin, spki, key, dir, link] = JSON.parse(await text(process.stdin));
const browser = await chromium.launch({
  args: ["--ignore-certificate-errors-spki-list=" + spki],
});
let step = "boot";
try {
  const page = await browser.newPage(devices["Pixel 7"]);
  await page.route("**/*", (r) =>
    new URL(r.request().url()).origin === origin ? r.continue() : r.abort(),
  );
  await page.goto(origin);
  await page
    .getByLabel("Choose files to share", { exact: true })
    .setInputFiles({
      name: "warmup.txt",
      mimeType: "text/plain",
      buffer: Buffer.of(1),
    });
  await page.getByText("Transfer engine ready.", { exact: true }).waitFor();
  await page.evaluate(() => {
    Object.defineProperty(window, "showSaveFilePicker", {
      value: undefined,
      configurable: true,
    });
    const dial = window.tailshareDial;
    window.tailshareDial = (options) =>
      dial({ ...options, derpMapURL: location.origin + "/derpmap.json" });
    const io = window.tailshareIO;
    let count = 0,
      cut = false;
    window.tailshareIO = async (op, id, data) => {
      const result = await io(op, id, data);
      if (
        op === "read" &&
        result &&
        !cut &&
        (count += result.length) > 512 * 1024
      ) {
        cut = true;
        await io("close", id);
        throw new DOMException("connection interrupted", "AbortError");
      }
      return result;
    };
  });
  step = "connect";
  const click = (name) =>
    page.getByRole("button", { name, exact: true }).click({ timeout: 20000 });
  await click("Receive files");
  await page.getByLabel("Share link or key").fill(key);
  await click("Connect to sender");
  await click("Album");
  await page.getByText(/Available while the daemon is online/).waitFor();
  assert.equal(await page.getByText(/Keep both browsers open/).count(), 0);
  const download = async (name) => {
    const saved = page.waitForEvent("download", { timeout: 30000 });
    const start = performance.now();
    await click("Download " + name);
    const file = await saved;
    const path = await file.path();
    const elapsed = performance.now() - start;
    assert.equal(file.suggestedFilename(), name);
    assert.ok(
      (await readFile(path)).equals(await readFile(join(dir, name))),
      "downloaded bytes differ",
    );
    return elapsed;
  };
  step = "resume";
  await download("track.bin");
  step = "changed source";
  await writeFile(join(dir, "track.bin"), "updated bytes");
  await writeFile(join(dir, "notes.txt"), "live addition");
  await click("Download track.bin");
  await page
    .getByText(/Refresh the file list and try again/)
    .waitFor({ timeout: 8000 });
  step = "refresh";
  await click("Refresh file list");
  await page.getByText("notes.txt", { exact: true }).waitFor();
  await download("track.bin");
  await download("notes.txt");
  step = "ZIP";
  const saved = page.waitForEvent("download", { timeout: 15000 });
  await click("Download all as ZIP");
  const zip = unzipSync(await readFile(await (await saved).path()));
  assert.equal(Buffer.from(zip["Album/notes.txt"]).toString(), "live addition");
  assert.equal(Buffer.from(zip["Album/track.bin"]).toString(), "updated bytes");
  step = "removal";
  await rm(join(dir, "notes.txt"));
  await click("Refresh file list");
  await page
    .getByText("notes.txt", { exact: true })
    .waitFor({ state: "hidden" });
  if (process.env.TAILSHARE_BROWSER_PERF === "1") {
    step = "timed browser downloads";
    const name = "perf.bin";
    await writeFile(join(dir, name), randomBytes(32 * 1024 * 1024));
    await click("Refresh file list");
    await page.getByText(name, { exact: true }).waitFor();
    const times = [];
    for (let i = 0; i < 3; i++) times.push(await download(name));
    console.log(JSON.stringify(times));
  }
  step = "link confirmation";
  await click("Disconnect");
  assert.equal(new URL(link).origin, origin);
  await page.evaluate((url) => location.assign(url), link);
  await page.getByRole("button", { name: "Browse first" }).waitFor();
  assert.equal(new URL(page.url()).hash, "");
  await click("Browse first");
  await download("track.bin");
  await click("Disconnect");
} catch (error) {
  // Keep capability strings and local paths out of failure reports.
  console.error(
    step,
    error.name,
    String(error.message)
      .split(String.fromCharCode(10))[0]
      .replaceAll(key, "[redacted]")
      .replaceAll(new URL(link).hash.slice(1), "[redacted]")
      .slice(0, 160),
  );
  process.exitCode = 1;
} finally {
  await browser.close();
}
