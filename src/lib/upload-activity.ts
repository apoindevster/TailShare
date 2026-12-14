import type { HostTransfer } from "./session";

export const UPLOAD_HISTORY_LIMIT = 20;
export type UploadActivity = { transfers: HostTransfer[]; bytesSent: number };
export const emptyUploadActivity = (): UploadActivity => ({
  transfers: [],
  bytesSent: 0,
});

// Keep active uploads plus a bounded, memory-only history. Only presentation is
// coalesced: the transport still applies backpressure and checks every chunk.
export function uploadActivityReporter(
  commit: (activity: UploadActivity) => void,
  interval = 100,
) {
  const transfers = new Map<number, HostTransfer>();
  let bytesSent = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let last = -Infinity;
  const cancel = () => {
    clearTimeout(timer);
    timer = undefined;
  };
  const flush = () => {
    cancel();
    last = performance.now();
    commit({
      transfers: [...transfers.values()]
        .reverse()
        .sort(
          (a, b) =>
            Number(b.state === "sending") - Number(a.state === "sending"),
        ),
      bytesSent,
    });
  };
  const prune = () => {
    const finished = [...transfers.values()].filter(
      (t) => t.state !== "sending",
    );
    // Terminal updates move to the end, so a slow upload that just finished
    // remains visible even if many newer requests completed in the meantime.
    for (const transfer of finished.slice(0, -UPLOAD_HISTORY_LIMIT))
      transfers.delete(transfer.id);
  };
  return {
    report(transfer: HostTransfer) {
      const previous = transfers.get(transfer.id);
      bytesSent += Math.max(
        0,
        transfer.bytes - (previous?.bytes ?? transfer.resumedFrom ?? 0),
      );
      if (transfer.state !== "sending") transfers.delete(transfer.id);
      transfers.set(transfer.id, transfer);
      prune();
      if (
        !previous ||
        previous.state !== transfer.state ||
        performance.now() - last >= interval
      )
        flush();
      else if (!timer)
        timer = setTimeout(flush, interval - (performance.now() - last));
    },
    interrupt() {
      for (const [id, transfer] of [...transfers])
        if (transfer.state === "sending") {
          transfers.delete(id);
          transfers.set(id, { ...transfer, state: "interrupted" });
        }
      prune();
      flush();
    },
    reset() {
      cancel();
      transfers.clear();
      bytesSent = 0;
      last = -Infinity;
      commit(emptyUploadActivity());
    },
    dispose: cancel,
  };
}
