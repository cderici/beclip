import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  timeout: 120_000,
  retries: 0,
  reporter: "list",
  use: {
    baseURL: process.env.BECLIP_URL ?? "http://localhost:8080",
    browserName: "chromium",
  },
});
