import { test as base, expect, type Page } from '@playwright/test';
import { randomBytes } from 'node:crypto';
import { mkdirSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { checkTarget } from './target';

export interface Account { email: string; password: string }

// Vault allows 30 requests a minute per address to /api/v1/auth/. The suite
// counts its own and waits before an action that would go past 24.
const AUTH_PER_MINUTE = 24;
const authCalls: number[] = [];

export const test = base.extend<{ target: void }>({
  // For every test, and before a browser opens.
  target: [async ({ baseURL }, use) => {
    checkTarget(baseURL);
    await use();
  }, { auto: true }],
  page: async ({ page }, use) => {
    page.on('request', (r) => { if (r.url().includes('/api/v1/auth/')) authCalls.push(Date.now()); });
    // Other clients on this address share the limit, so pacing alone cannot
    // promise to stay under it. When the server says "too many requests",
    // wait as long as it asks and send the same request again, so the page
    // sees the real answer.
    await page.route('**/api/v1/auth/**', async (route) => {
      for (let attempt = 0; ; attempt++) {
        checkTarget(route.request().url()); // sent from Node: a redirect in the browser does not apply
        const response = await route.fetch().catch(() => null);
        if (!response) return route.abort().catch(() => {}); // the page is closing
        if (response.status() !== 429 || attempt === 3) return route.fulfill({ response });
        const body = await response.json().catch(() => ({}));
        await new Promise((r) => setTimeout(r, ((body.retry_after ?? 20) + 1) * 1000));
      }
    });
    await use(page);
    await page.unrouteAll({ behavior: 'ignoreErrors' });
  },
});

/** Waits until the next few sign-in requests fit under the server's limit. */
export async function paceAuth(page: Page, needed = 4) {
  for (;;) {
    const now = Date.now();
    while (authCalls.length && authCalls[0] < now - 60_000) authCalls.shift();
    if (authCalls.length + needed <= AUTH_PER_MINUTE) return;
    await page.waitForTimeout(authCalls[0] + 60_000 - now + 250);
  }
}

// A throwaway's sign-in is on disk before the account exists and goes when the
// account is proved deleted, so a run that breaks never strands an account.
const ACCOUNTS = join(__dirname, '..', '.accounts');
const accountFile = (a: Account) => join(ACCOUNTS, `${a.email}.json`);

export function throwaway(): Account {
  const a = {
    email: `vault-e2e-${randomBytes(6).toString('hex')}@example.com`,
    // Meets the sign-up rules: 8+ characters, upper, lower and a digit.
    password: `Ee2e-${randomBytes(9).toString('base64url')}9`,
  };
  mkdirSync(ACCOUNTS, { recursive: true, mode: 0o700 });
  writeFileSync(accountFile(a), JSON.stringify(a), { mode: 0o600 });
  return a;
}

/** The dashboard is open: the vault is unlocked. */
export async function expectOpen(page: Page) {
  await expect(page.getByRole('button', { name: 'Add', exact: true })).toBeVisible({ timeout: 30_000 });
}

/**
 * Gets from a just-submitted sign-in or sign-up to an open vault, whichever
 * way this build does it: sign-up may send the person to sign in, and sign-in
 * may or may not ask for the master password again.
 */
export async function reachOpenVault(page: Page, a: Account) {
  const add = page.getByRole('button', { name: 'Add', exact: true });
  const unlock = page.locator('#masterPassword');
  // The sign-in form, not the sign-up form that is still on screen for a
  // moment after "Create Account" is pressed.
  const signIn = page.locator('form:has(input[name=email]):not(:has(input[name=confirmPassword])):has(button[type=submit]:enabled) input[name=email]');
  for (let i = 0; i < 3; i++) {
    await expect(add.or(unlock).or(signIn).first()).toBeVisible({ timeout: 30_000 });
    if (await add.isVisible()) return;
    if (await unlock.isVisible()) {
      await unlock.fill(a.password);
      await page.getByRole('button', { name: 'Unlock Vault', exact: true }).click();
      await expectOpen(page);
      return;
    }
    await signInForm(page, a);
  }
  await expectOpen(page);
}

export async function signInForm(page: Page, a: Account) {
  await paceAuth(page);
  await page.locator('input[name=email]').fill(a.email);
  await page.locator('input[name=password]').fill(a.password);
  // The form stays on screen while the sign-in runs, so its being visible does
  // not mean nobody is signed in: wait for the answer, or for there being none.
  const asked = page.waitForRequest((r) => r.url().endsWith('/api/v1/auth/login'));
  await page.locator('form button[type=submit]').first().click();
  await (await asked).response();
}

export async function signUp(page: Page, a: Account) {
  await page.goto('/register', { waitUntil: 'networkidle' });
  await expect(page.getByRole('button', { name: /create account/i })).toBeVisible();
  // Fill and check each field: a fill that lands during a re-render is lost.
  for (const [name, value] of [['email', a.email], ['password', a.password], ['confirmPassword', a.password]]) {
    const field = page.locator(`input[name=${name}]`);
    await expect(async () => {
      await field.fill(value);
      await expect(field).toHaveValue(value, { timeout: 1_000 });
    }).toPass({ timeout: 10_000 });
  }
  await paceAuth(page, 6);
  const answer = page.waitForResponse((r) => r.url().endsWith('/api/v1/auth/register'));
  await page.getByRole('button', { name: /create account/i }).click();
  const r = await answer;
  expect(r.status(), `sign-up answered ${r.status()} ${(await r.text()).slice(0, 120)}`).toBeLessThan(400);
  await reachOpenVault(page, a);
}

/** Deletes the account through Settings, and proves it is gone. */
export async function deleteAccount(page: Page, a: Account) {
  await page.goto('/settings');
  const unlock = page.locator('#masterPassword');
  if (await unlock.isVisible({ timeout: 5_000 }).catch(() => false)) {
    await unlock.fill(a.password);
    await page.getByRole('button', { name: 'Unlock Vault', exact: true }).click();
  }
  await paceAuth(page, 6);
  await page.locator('#delete-confirm').fill('DELETE');
  await page.getByRole('button', { name: 'Delete my account' }).click();
  // Deleting asks the person to confirm it is them. The dialog can take a
  // few seconds; wait for it, or for the sign-in page if none is asked.
  const dialog = page.getByRole('dialog', { name: "Confirm it's you" });
  await expect(dialog.or(page.locator('input[name=email]')).first()).toBeVisible({ timeout: 30_000 });
  if (await dialog.isVisible()) {
    await dialog.getByLabel('Master password').fill(a.password);
    await dialog.getByRole('button', { name: 'Confirm with password' }).click();
  }
  await expect(page).toHaveURL(/\/login/, { timeout: 30_000 });
  await expectGone(page, a);
}

/** Signing in as the account, the way a person would, is refused. */
export async function expectGone(page: Page, a: Account) {
  await page.goto('/login', { waitUntil: 'networkidle' });
  // Before the timer below starts: this wait can be longer than the timer.
  await paceAuth(page, 6);
  const answer = page.waitForResponse((r) => r.url().endsWith('/api/v1/auth/login') && r.request().method() === 'POST');
  await signInForm(page, a);
  expect((await answer).status(), 'the deleted account must not sign in').toBe(401);
  await expect(page).toHaveURL(/\/login/);
  rmSync(accountFile(a), { force: true });
}

export async function addLogin(page: Page, name: string, notes: string) {
  await page.getByRole('button', { name: 'Add', exact: true }).click();
  await page.getByPlaceholder('e.g., GitHub').fill(name);
  await page.getByPlaceholder('Password').first().fill(`pw-${randomBytes(6).toString('hex')}`);
  await page.getByPlaceholder('Optional notes...').fill(notes);
  await page.getByRole('button', { name: 'Add Item' }).click();
  await expect(page.locator('.vault-item .vault-item-title', { hasText: name })).toBeVisible();
}

/** The page does not scroll sideways at this width. */
export async function expectNoSidewaysScroll(page: Page) {
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  expect(overflow, 'horizontal overflow in px').toBeLessThanOrEqual(1);
}

/** Folders are a drawer on a phone and a side panel on a wide screen. */
export async function openFolders(page: Page) {
  const show = page.getByRole('button', { name: 'Show folders' });
  if (await show.first().isVisible()) await show.first().click();
  await expect(page.getByRole('button', { name: 'New Folder' })).toBeInViewport();
}

export async function addFolder(page: Page, name: string) {
  await openFolders(page);
  await page.getByRole('button', { name: 'New Folder' }).click();
  await page.getByPlaceholder('Folder name').fill(name);
  await page.getByPlaceholder('Folder name').press('Enter');
  await expect(page.getByRole('button', { name: `Rename folder ${name}` })).toBeAttached();
}

/** Closes the phone's folder drawer; nothing to do on a wide screen. */
export async function closeFolders(page: Page) {
  if ((page.viewportSize()?.width ?? 0) < 768) await page.getByTitle('Hide sidebar').click();
}
