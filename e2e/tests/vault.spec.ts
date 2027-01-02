/**
 * vault-core R48: one throwaway account per test, walking the requirements
 * that are live. A requirement whose fix is not deployed yet is a
 * test.fixme naming it, flipped to a test when it ships.
 */
import { readFileSync } from 'node:fs';
import { expect, type Page } from '@playwright/test';
import { test, throwaway, signUp, deleteAccount, addLogin, expectNoSidewaysScroll, signInForm, reachOpenVault, openFolders, addFolder, closeFolders } from './helpers';

test('sign-in and sign-up pages fit the screen and label their fields', async ({ page }) => {
  for (const path of ['/login', '/register']) {
    await page.goto(path);
    await expect(page.locator('input[name=email]')).toBeVisible();
    await expectNoSidewaysScroll(page);
  }
});

test('wrong sign-in details are refused in plain words, not silently (R5)', async ({ page }) => {
  await page.goto('/login');
  await signInForm(page, { email: 'nobody-e2e@example.com', password: 'Not-the-password-1' });
  await expect(page.getByRole('status').filter({ hasText: /failed|invalid|incorrect/i }).first()).toBeVisible();
  await expect(page).toHaveURL(/\/login/);
});

test('a new account starts with an empty vault, saves an item, and keeps it after a reload', async ({ page }) => {
  const a = throwaway();
  await signUp(page, a);
  try {
    await expect(page.getByText('Your vault is empty')).toBeVisible();
    await expectNoSidewaysScroll(page);
    await addLogin(page, 'Marina', 'The spare boat key is under the mat');

    await page.reload();
    await reachOpenVault(page, a);
    await expect(page.locator('.vault-item .vault-item-title', { hasText: 'Marina' })).toBeVisible();
  } finally {
    await deleteAccount(page, a);
  }
});

test('a wrong master password keeps the vault locked and says so', async ({ page }) => {
  const a = throwaway();
  await signUp(page, a);
  try {
    // Sign out and back in, then type the wrong master password.
    await page.context().clearCookies();
    await page.evaluate(() => localStorage.clear());
    await page.goto('/login');
    await signInForm(page, a);
    const unlock = page.locator('#masterPassword');
    if (await unlock.isVisible({ timeout: 20_000 }).catch(() => false)) {
      await unlock.fill('Wrong-master-1');
      await page.getByRole('button', { name: 'Unlock Vault', exact: true }).click();
      await expect(page.getByText('Invalid master password').first()).toBeVisible();
      await expect(page.getByRole('button', { name: 'Add', exact: true })).toHaveCount(0);
    } else {
      test.info().annotations.push({ type: 'note', description: 'this build unlocks at sign-in (vault-keys K2); the wrong-password path is the lock screen only' });
    }
  } finally {
    await reachOpenVault(page, a);
    await deleteAccount(page, a);
  }
});


const item = (page: Page, name: string) => page.locator('.vault-item .vault-item-title', { hasText: name });

test('a sign-in that cannot reach Vault says so (R5)', async ({ page }) => {
  await page.goto('/login', { waitUntil: 'networkidle' });
  await page.route('**/api/v1/auth/**', (r) => r.abort('connectionrefused'));
  await signInForm(page, { email: 'nobody-e2e@example.com', password: 'Not-the-password-1' });
  await expect(page.getByText('Could not reach Vault. Check your connection and try again.').first()).toBeVisible();
});

test('every sign-in, sign-up, item and generator field has a label (R19)', async ({ page }) => {
  await page.goto('/login');
  for (const label of ['Email', 'Password']) await expect(page.getByLabel(label, { exact: false }).first()).toBeVisible();
  await expectAllFieldsNamed(page);
  await page.goto('/register');
  await expect(page.locator('input[name=confirmPassword]')).toBeVisible();
  await expectAllFieldsNamed(page);

  const a = throwaway();
  await signUp(page, a);
  try {
    await page.getByRole('button', { name: 'Add', exact: true }).click();
    await expect(page.getByLabel('Name *')).toBeVisible();
    await expectAllFieldsNamed(page);
    await page.reload();
    await reachOpenVault(page, a);
    await page.getByRole('button', { name: 'Generate password' }).click();
    await expect(page.getByRole('button', { name: 'Done' })).toBeVisible();
    await expectAllFieldsNamed(page);
  } finally {
    await page.reload();
    await deleteAccount(page, a);
  }
});

test('sign-up says it worked (R2); a new vault offers import by no single product (R33, R41)', async ({ page }) => {
  const a = throwaway();
  // Toasts go after a few seconds, so record every one that appears.
  await recordToasts(page);
  await signUp(page, a);
  try {
    expect(await toasts(page), 'messages shown during sign-up').toContainEqual(expect.stringContaining('Account created successfully'));
    await expect(page.locator('.vault-item')).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'Import from another password manager' })).toBeVisible();
  } finally {
    await deleteAccount(page, a);
  }
});

test('export warns first, keeps folders, and imports back (R34, R35)', async ({ page }) => {
  const a = throwaway();
  await signUp(page, a);
  try {
    await addFolder(page, 'Boats');
    await closeFolders(page);
    await page.getByRole('button', { name: 'Add', exact: true }).click();
    await page.getByLabel('Name *').fill('Marina');
    await page.getByLabel('Folder', { exact: true }).selectOption({ label: 'Boats' });
    await page.getByRole('button', { name: 'Add Item' }).click();
    await expect(item(page, 'Marina')).toBeVisible();

    // Cancel writes nothing; only the second button does.
    let downloads = 0;
    page.on('download', () => { downloads++; });
    const warning = page.getByRole('dialog', { name: 'Export your vault?' });
    await page.getByTitle('Export vault').click();
    await expect(warning).toContainText('plain text');
    await warning.getByRole('button', { name: 'Cancel' }).click();
    await expect(warning).toHaveCount(0);
    expect(downloads).toBe(0);

    await page.getByTitle('Export vault').click();
    const download = page.waitForEvent('download');
    await warning.getByRole('button', { name: 'Export plain-text file' }).click();
    const file = await (await download).path();
    expect(readFileSync(file, 'utf8')).toContain('Boats');

    // Without the folder, importing the file has to bring it back.
    await openFolders(page);
    page.once('dialog', (d) => d.accept());
    await page.getByRole('button', { name: 'Delete folder Boats' }).click();
    await expect(page.getByRole('button', { name: 'Delete folder Boats' })).toHaveCount(0);
    await closeFolders(page);
    await page.getByTitle('Import entries').click();
    await page.getByRole('button', { name: 'Cloistr Vault export' }).click();
    await page.locator('input[type=file]').setInputFiles({ name: 'vault.json', mimeType: 'application/json', buffer: readFileSync(file) });
    await expect(page.getByText('1 entry found')).toBeVisible();
    await page.getByRole('button', { name: /^Import \d+/ }).click();
    await expect(page.getByText('Import complete')).toBeVisible();
    await page.getByRole('button', { name: 'Done' }).click();
    await openFolders(page);
    await page.getByText('Boats', { exact: true }).click();
    await expect(page.getByRole('heading', { name: 'Boats' })).toBeAttached();
    await expect(item(page, 'Marina')).toHaveCount(1);
  } finally {
    await page.reload();
    await deleteAccount(page, a);
  }
});

test('search reads notes, Favorites filters, folders rename and delete, the generator opens (R17, R21, R27, R29, R30)', async ({ page }) => {
  const a = throwaway();
  await signUp(page, a);
  try {
    await addLogin(page, 'Marina', 'The spare boat key is under the mat');
    await addLogin(page, 'Email', 'nothing here');
    await page.getByPlaceholder('Search vault...').fill('boat key');
    await expect(item(page, 'Marina')).toBeVisible();
    await expect(item(page, 'Email')).toHaveCount(0);
    await page.getByPlaceholder('Search vault...').fill('');

    const favorites = page.getByRole('button', { name: 'Favorites' });
    await favorites.click();
    await expect(favorites).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('.vault-item')).toHaveCount(0);
    await favorites.click();
    await expect(page.locator('.vault-item')).toHaveCount(2);

    await addFolder(page, 'Home');
    await page.getByRole('button', { name: 'Rename folder Home' }).click();
    await page.getByRole('textbox', { name: 'Folder name' }).fill('Office');
    await page.getByRole('button', { name: 'Save folder name' }).click();
    await expect(page.getByRole('button', { name: 'Rename folder Office' })).toBeAttached();
    let asked = '';
    page.once('dialog', (d) => { asked = d.message(); return d.accept(); });
    await page.getByRole('button', { name: 'Delete folder Office' }).click();
    await expect(page.getByRole('button', { name: 'Delete folder Office' })).toHaveCount(0);
    expect(asked).toContain('It is empty.');
    await closeFolders(page);

    await page.getByRole('button', { name: 'Generate password' }).click();
    await page.getByRole('button', { name: 'Done' }).click();
  } finally {
    await page.reload();
    await deleteAccount(page, a);
  }
});

test('adding a passkey says so and lists it without a reload (R39)', async ({ page }) => {
  const a = throwaway();
  await recordToasts(page);
  await signUp(page, a);
  try {
    const cdp = await page.context().newCDPSession(page);
    await cdp.send('WebAuthn.enable');
    const { authenticatorId } = await cdp.send('WebAuthn.addVirtualAuthenticator', {
      options: { protocol: 'ctap2', transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserVerified: true },
    });
    await page.goto('/settings');
    await reachSettings(page, a);
    await page.getByRole('button', { name: 'Add Passkey' }).click();
    await page.getByPlaceholder(/MacBook Touch ID/).fill('Walk key');
    await page.getByRole('button', { name: 'Register Passkey' }).click();
    const dialog = page.getByRole('dialog', { name: "Confirm it's you" });
    await dialog.getByLabel('Master password').fill(a.password);
    await dialog.getByRole('button', { name: 'Confirm with password' }).click();
    await expect(page.getByText('Walk key', { exact: true })).toBeVisible();
    await expect(page.getByText('No passkeys registered yet')).toHaveCount(0);
    expect(await toasts(page), 'messages shown after adding').toContainEqual(expect.stringContaining('Passkey registered'));
    // It answers every request by itself. Left in, it would keep offering the
    // deleted account's passkey to the sign-in page's autofill, without end.
    await cdp.send('WebAuthn.removeVirtualAuthenticator', { authenticatorId });
  } finally {
    await deleteAccount(page, a);
  }
});

test('an email account reaches its settings and signs out from the open vault', async ({ page }) => {
  const a = throwaway();
  await signUp(page, a);
  try {
    await page.getByRole('link', { name: 'Settings' }).click();
    await expect(page.locator('#delete-confirm')).toBeVisible();
    await expect(page.locator('#masterPassword')).toHaveCount(0);
    await expectNoSidewaysScroll(page);
    await page.getByRole('button', { name: 'Sign out', exact: true }).click();
    await expect(page).toHaveURL(/\/login/);
    await page.reload();
    await expect(page.locator('input[name=email]')).toBeVisible();
    await signInForm(page, a);
    await reachOpenVault(page, a);
  } finally {
    await deleteAccount(page, a);
  }
});

test('passkey sign-in by email works, and an address without a passkey is told what to do', async ({ page }) => {
  const a = throwaway();
  await signUp(page, a);
  try {
    const cdp = await page.context().newCDPSession(page);
    await cdp.send('WebAuthn.enable');
    const { authenticatorId } = await cdp.send('WebAuthn.addVirtualAuthenticator', {
      options: { protocol: 'ctap2', transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserVerified: true },
    });
    await page.goto('/settings');
    await reachSettings(page, a);
    await page.getByRole('button', { name: 'Add Passkey' }).click();
    await page.getByPlaceholder(/MacBook Touch ID/).fill('Walk key');
    await page.getByRole('button', { name: 'Register Passkey' }).click();
    const dialog = page.getByRole('dialog', { name: "Confirm it's you" });
    await dialog.getByLabel('Master password').fill(a.password);
    await dialog.getByRole('button', { name: 'Confirm with password' }).click();
    await expect(page.getByText('Walk key', { exact: true })).toBeVisible();

    // The passkey here answers every request by itself, so without this the
    // sign-in page's autofill would sign in before the button is pressed.
    await page.route('**/auth/webauthn/login/begin/discoverable', (route) => route.abort());
    await page.getByRole('button', { name: 'Sign out', exact: true }).click();
    await expect(page).toHaveURL(/\/login/);
    await page.getByRole('button', { name: 'Passkey', exact: true }).click();
    const signIn = page.getByRole('button', { name: 'Sign in with Email + Passkey' });

    // Different addresses: the answer names one passkey for some, two for others.
    for (let i = 0; i < 4; i++) {
      await page.locator('#passkeyEmail').fill(`nobody-e2e-${Date.now()}-${i}@example.com`);
      const begun = page.waitForResponse((r) => r.url().endsWith('/auth/webauthn/login/begin'));
      await signIn.click();
      expect((await begun).status()).toBe(200);
      await expect(page.getByText('No passkey was used. If you have none for this email address, sign in another way.').first()).toBeVisible();
      await expect(signIn).toBeEnabled();
      await expect(page).toHaveURL(/\/login/);
    }

    await page.locator('#passkeyEmail').fill(a.email);
    const finish = page.waitForResponse((r) => r.url().endsWith('/auth/webauthn/login/finish'));
    await signIn.click();
    expect((await finish).status()).toBe(200);
    await expect(page).not.toHaveURL(/\/login/);
    await cdp.send('WebAuthn.removeVirtualAuthenticator', { authenticatorId });
    await reachOpenVault(page, a);
  } finally {
    // Stopped while signed out: the account can only be deleted signed in.
    if (/\/login/.test(page.url())) {
      await page.goto('/login');
      await signInForm(page, a);
      await reachOpenVault(page, a);
    }
    await deleteAccount(page, a);
  }
});

test.fixme('a Lock button locks at once (vault-keys K3, !206)', async () => {});

/** Settings, past the lock screen when a full page load locked the vault. */
async function reachSettings(page: Page, a: { password: string }) {
  const add = page.getByRole('button', { name: 'Add Passkey' });
  const unlock = page.locator('#masterPassword');
  await expect(add.or(unlock).first()).toBeVisible();
  await page.waitForTimeout(1_000);
  if (await unlock.isVisible()) {
    await unlock.fill(a.password);
    await page.getByRole('button', { name: 'Unlock Vault', exact: true }).click();
    await expect(unlock).toHaveCount(0);
  }
}

/** Every visible field has a name from a label, not only a placeholder. */
async function expectAllFieldsNamed(page: Page) {
  const unnamed = await page.locator('input:visible, select:visible, textarea:visible').evaluateAll((els) =>
    (els as HTMLInputElement[])
      .filter((e) => !e.labels?.length && !e.getAttribute('aria-label') && !e.getAttribute('aria-labelledby'))
      .map((e) => `${e.tagName.toLowerCase()} type=${e.type} placeholder=${e.placeholder ?? ''}`));
  expect(unnamed, `fields with no label on ${page.url()}`).toEqual([]);
}

async function recordToasts(page: Page) {
  await page.addInitScript(() => {
    const seen: string[] = JSON.parse(sessionStorage.getItem('e2e-toasts') ?? '[]');
    new MutationObserver(() => {
      for (const e of document.querySelectorAll('[role=status]')) {
        const t = e.textContent?.trim();
        if (t && !seen.includes(t)) { seen.push(t); sessionStorage.setItem('e2e-toasts', JSON.stringify(seen)); }
      }
    }).observe(document, { childList: true, subtree: true, characterData: true });
  });
}
const toasts = (page: Page): Promise<string[]> => page.evaluate(() => JSON.parse(sessionStorage.getItem('e2e-toasts') ?? '[]'));
