import { defineConfig } from '@playwright/test'

const PORT = 7893

export default defineConfig({
  testDir: 'e2e',
  outputDir: 'test-results',
  // 每个用例自己建会，互不影响，共用一套演示栈。
  fullyParallel: true,
  workers: 3,
  timeout: 60_000,
  expect: { timeout: 15_000 },
  use: { baseURL: `http://127.0.0.1:${PORT}`, locale: 'zh-CN', trace: 'off' },
  webServer: {
    command: 'node demo/serve.ts',
    env: { PORT: String(PORT) },
    url: `http://127.0.0.1:${PORT}`,
    timeout: 120_000,
    stdout: 'pipe',
    gracefulShutdown: { signal: 'SIGTERM', timeout: 15_000 },
  },
})
