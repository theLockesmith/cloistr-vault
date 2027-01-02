/** The suite does not touch a Vault it was not told to. Needs no browser and no Vault. */
import { spawnSync } from 'node:child_process';
import { join } from 'node:path';
import { test, expect } from '@playwright/test';
import { checkTarget } from './target';

const LIVE = 'https://vault.cloistr.xyz';

test('this machine and staging are fine', () => {
  for (const url of ['http://localhost:7710', 'http://127.0.0.1:7710/login', 'http://[::1]:7710', 'https://vault.staging.cloistr.xyz']) {
    expect(() => checkTarget(url, undefined), url).not.toThrow();
  }
});

test('the live site, and anything unknown or that only looks fine, is refused', () => {
  for (const url of [
    LIVE, `${LIVE}:443/login`, 'https://VAULT.cloistr.xyz', 'https://staging.cloistr.xyz.example.com',
    'https://localhost.example.com', 'https://localhost@vault.cloistr.xyz', 'https://vaultstaging.cloistr.xyz', 'vault.cloistr.xyz', '', undefined,
  ]) {
    expect(() => checkTarget(url, undefined), String(url)).toThrow(/E2E_ALLOW_HOST/);
  }
});

test('only the host that is named is allowed, not just any value', () => {
  expect(() => checkTarget(LIVE, 'vault.cloistr.xyz')).not.toThrow();
  for (const allowed of ['1', 'true', 'cloistr.xyz', 'vault.staging.cloistr.xyz', '']) {
    expect(() => checkTarget(LIVE, allowed), allowed).toThrow(/E2E_ALLOW_HOST/);
  }
});

test('a real run is stopped before a browser opens', () => {
  const { E2E_ALLOW_HOST: _, ...env } = process.env;
  const run = spawnSync(process.execPath, [
    join(__dirname, '..', 'node_modules', '@playwright', 'test', 'cli.js'),
    'test', 'vault.spec', 'cleanup.spec', '--project=desktop-1400', '--reporter=json',
  ], {
    cwd: join(__dirname, '..'),
    // No such host (.invalid), and no browser to open: if the check is ever
    // lost, this test fails without reaching anything.
    env: { ...env, VAULT_URL: 'https://vault.invalid', PW_CHROMIUM: '/nonexistent', E2E_CLEANUP: '/nonexistent' },
    encoding: 'utf8',
    maxBuffer: 64 << 20,
  });
  const results: { title: string; status: string; message: string }[] = [];
  const walk = (suite: any) => {
    suite.suites?.forEach(walk);
    suite.specs?.forEach((s: any) => s.tests.forEach((t: any) => {
      const r = t.results[0];
      results.push({ title: s.title, status: r.status, message: r.error?.message ?? '' });
    }));
  };
  JSON.parse(run.stdout).suites.forEach(walk);
  const ran = results.filter((r) => r.status !== 'skipped');
  expect(ran.length).toBeGreaterThan(5);
  for (const r of ran) expect(r.message, r.title).toContain('do not run against vault.invalid');
});
