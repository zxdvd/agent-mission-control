import { defineConfig } from '@playwright/test'

const baseURL = 'http://127.0.0.1:18971'

export default defineConfig({
  testDir: './tests',
  workers: 1,
  use: {
    baseURL,
    viewport: { width: 1440, height: 1000 },
    trace: 'retain-on-failure',
    launchOptions: { executablePath: process.env.PMC_TEST_CHROMIUM },
  },
  webServer: {
    command: 'node ./tests/server.mjs',
    url: baseURL,
    reuseExistingServer: false,
    timeout: 30_000,
  },
})
