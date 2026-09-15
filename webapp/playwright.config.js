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
    command: "tmp=$(mktemp -d); trap 'rm -rf \"$tmp\"' EXIT; go run ./cmd/graphdb exec \"$tmp/graph.db\" 'CREATE (:Person {name:\"Alice\", age:30})' >/dev/null && exec go run ./cmd/graphdb serve \"$tmp/graph.db\" --port 0 --web --web-port 18080",
    cwd: '..',
    reuseExistingServer: !process.env.CI,
    timeout: 120000,
  },
});
