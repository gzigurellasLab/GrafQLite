import { defineConfig, devices } from '@playwright/test';

export default defineConfig({
  testDir: './tests/e2e',
  fullyParallel: false,
  forbidOnly: Boolean(process.env.CI),
  retries: process.env.CI ? 2 : 0,
  reporter: process.env.CI ? 'github' : 'list',
  use: {
    baseURL: 'http://127.0.0.1:18080',
    trace: 'on-first-retry',
    ...devices['Desktop Chrome'],
  },
  webServer: {
    command: 'bash webapp/tests/e2e/start-web-server.sh',
    cwd: '..',
    url: 'http://127.0.0.1:18080/',
    reuseExistingServer: !process.env.CI,
    timeout: 120000,
  },
});
