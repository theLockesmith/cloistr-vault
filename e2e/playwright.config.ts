import { defineConfig, devices } from '@playwright/test';

// VAULT_URL is the Vault under test: the CI service, a local compose stack,
// or, with E2E_ALLOW_HOST, the live site. Every test makes its own throwaway account and deletes
// it. The sign-in endpoints allow 30 requests a minute per address, so the
// suite runs one test at a time.
export default defineConfig({
  testDir: './tests',
  fullyParallel: false,
  workers: 1,
  retries: 0,
  timeout: 300_000,
  expect: { timeout: 20_000 },
  reporter: [['list'], ['html', { open: 'never', outputFolder: 'report' }]],
  use: {
    baseURL: process.env.VAULT_URL ?? 'http://localhost:7710',
    // Without this a wrong selector eats the whole test, and its clean-up with it.
    actionTimeout: 30_000,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    // A browser already on this machine, when Playwright's own is not installed.
    launchOptions: process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {},
  },
  projects: [
    { name: 'desktop-1400', use: { ...devices['Desktop Chrome'], viewport: { width: 1400, height: 900 } } },
    { name: 'phone-390', use: { ...devices['Desktop Chrome'], viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true } },
  ],
});
