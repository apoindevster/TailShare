// The recovery fixture serves dist/ and a loopback DERP relay itself.
// Separate runs can use independent ephemeral ports and output directories.
import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "tests/e2e",
  testMatch: "large-file.spec.ts",
  projects: [{ name: "mobile-chrome" }],
  reporter: "line",
  retries: 0,
  workers: 1,
});
