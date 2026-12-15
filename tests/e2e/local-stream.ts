import { expect, type Page } from "@playwright/test";

// Test-only control for the two tabs in a single, isolated browser context.
// Keep the real share protocol, hashing, ZIP and save path. Replace worker I/O
// with a local byte stream fragmented into roughly the observed read sizes.
export async function localStream(tab: Page, channel: string) {
  await expect(
    tab.getByText("Transfer engine ready.", { exact: true }),
  ).toBeVisible();
  await tab.evaluate((name) => {
    const port = new BroadcastChannel(name);
    const queue: (Uint8Array | null)[] = [];
    let waiting: ((value: Uint8Array | null) => void) | undefined;
    let accept: ((id: number) => void) | undefined;
    port.onmessage = ({ data }) => {
      if (data === "connect") return accept?.(1);
      if (waiting) {
        const resolve = waiting;
        waiting = undefined;
        resolve(data);
      } else queue.push(data);
    };
    window.tailshareListen = async ({ onConnection }) => {
      accept = onConnection;
      return { id: 1, addr: "tc" + "a".repeat(100) };
    };
    window.tailshareDial = async () => {
      port.postMessage("connect");
      return 1;
    };
    window.tailshareIO = async (op, _id, bytes) => {
      if (op === "read") {
        if (queue.length) return queue.shift()!;
        return new Promise((resolve) => {
          waiting = resolve;
        });
      }
      if (op === "write" && bytes) {
        for (let i = 0; i < bytes.length; i += 2048)
          port.postMessage(bytes.slice(i, i + 2048));
      } else if (op === "close") port.postMessage(null);
      return null;
    };
    window.tailshareStop = () => {
      accept = undefined;
    };
  }, channel);
}
