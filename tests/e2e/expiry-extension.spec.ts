import { test, expect } from "@playwright/test";
import { readFile } from "node:fs/promises";

test("real Tailcat WASM updates receiver expiry during a transfer and keeps the same link", async ({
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
  const context = await browser.newContext();
  const sender = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  sender.on("pageerror", (e) => errors.push(e.message));
  const payload = Buffer.alloc(1024 * 1024, 37);
  try {
    await sender.goto("/");
    await sender
      .getByLabel("Choose files to share", { exact: true })
      .setInputFiles({
        name: "synthetic-extension.bin",
        mimeType: "application/octet-stream",
        buffer: payload,
      });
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
    const original = await page
      .locator(".expires-at time")
      .getAttribute("datetime");
    await sender.evaluate(() => {
      const io = window.tailshareIO;
      let writes = 0;
      window.tailshareIO = async (op, id, data) => {
        if (op === "write" && data?.[0] === 2 && ++writes === 2)
          await new Promise<void>((resolve) =>
            window.addEventListener("test-release-upload", () => resolve(), {
              once: true,
            }),
          );
        return io(op, id, data);
      };
    });
    const completed = page.waitForEvent("download");
    await page
      .getByRole("button", { name: "Download separately", exact: true })
      .click();
    await expect(
      sender
        .getByRole("region", { name: "Uploads", exact: true })
        .getByRole("progressbar"),
    ).toHaveAttribute("value", "65536");
    await sender.getByLabel("Extend link validity").selectOption("15");
    await sender
      .getByRole("button", { name: "Extend share", exact: true })
      .click();
    await expect(input).toHaveValue(link);
    const extended = new Date(
      Date.parse(original!) + 15 * 60_000,
    ).toISOString();
    await expect(sender.locator(".expires-at time")).toHaveAttribute(
      "datetime",
      extended,
    );
    await sender.evaluate(() =>
      window.dispatchEvent(new Event("test-release-upload")),
    );
    await expect(page.locator(".expires-at time")).toHaveAttribute(
      "datetime",
      extended,
    );
    const download = await completed;
    expect(await readFile((await download.path())!)).toEqual(payload);
    await expect(
      page.getByText("File verified.", { exact: false }),
    ).toBeVisible();
    // The idle receiver also hears subsequent policy changes without another get.
    await sender.getByLabel("Extend link validity").selectOption("never");
    await sender
      .getByRole("button", { name: "Extend share", exact: true })
      .click();
    await expect(page.locator(".expires-at")).toContainText("No time limit");
    await page.getByRole("button", { name: "Disconnect", exact: true }).click();
    expect(errors).toEqual([]);
  } finally {
    page.on("dialog", (dialog) => dialog.accept());
    await page.goto("about:blank");
    await context.close();
  }
});
