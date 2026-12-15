// Export numeric observations, never paths, file names or connection details.
// Usage: node scripts/recovery-results.mjs test-results/recovery-*
import assert from "node:assert/strict";
import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";

const rows = [];
const dirs = process.argv.slice(2);
assert(dirs.length, "Pass one or more Playwright output directories");
for (const dir of dirs) {
  const run = JSON.parse(await readFile(join(dir, ".last-run.json"), "utf8"));
  assert.equal(run.status, "passed", "Include only completed test runs");
  const files = (await readdir(dir, { recursive: true })).filter((file) =>
    file.endsWith("large-file.json"),
  );
  assert(files.length, "No large-file measurements found");
  for (const file of files.sort()) {
    const r = JSON.parse(await readFile(join(dir, file), "utf8"));
    assert(r.finished && r.verified, "Incomplete or unverified download");
    assert(!r.severStream, "Use TAILSHARE_SINGLE_FAULT=1 for comparable runs");
    assert(["receiver", "sender", "slow", "baseline"].includes(r.mode));
    assert(
      ["off", "read", "chunk", "adaptive", "integrated"].includes(r.earlyRetry),
    );
    rows.push({
      file_bytes: r.saved,
      mode: r.mode,
      trigger_bytes: r.outageAt,
      outage_s: r.outageSeconds,
      slow_bytes_per_s: r.slowBps ?? 0,
      policy: r.earlyRetry,
      minimum_kib_per_15s:
        r.earlyRetry === "adaptive" ? (r.minimumKiB ?? 10) : "",
      next_8_mib_ms: r.nextEightMiBMs || "",
      total_ms: Math.round(r.seconds * 1000),
      longest_write_gap_ms: Math.round(r.maxGapMs),
      early_retries: r.earlyRetries,
      deferred: r.deferred === undefined ? "" : Number(r.deferred),
      resume_requests: r.requests.length - 1,
      recheck_ms: r.checks.reduce((sum, check) => sum + check.ms, 0),
      paced_bytes: r.pacedBytes ?? 0,
    });
  }
}
console.log(Object.keys(rows[0]).join(","));
for (const row of rows) console.log(Object.values(row).join(","));
