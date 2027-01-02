/**
 * Signing out from the shared header menu clears the page at once, whatever the
 * signer does. Uses the real @cloistr/ui menu, so a change to it that breaks
 * this shows up here.
 */
import React from 'react';
import { render, screen, act, fireEvent, waitFor, cleanup } from '@testing-library/react';
import axios from 'axios';
import { BrowserRouter } from 'react-router-dom';
import toast from 'react-hot-toast';
import App from './App';
import * as vaultCrypto from './crypto/vault';

vi.mock('react-hot-toast', () => {
  const toast: any = vi.fn();
  toast.success = vi.fn();
  toast.error = vi.fn();
  return { __esModule: true, default: toast };
});
vi.mock('@cloistr/collab-common/config', async (original) => ({
  ...(await original<any>()),
  getServiceConfig: () => ({ signerUrl: 'https://signer.test', relayUrl: 'wss://relay.test' }),
}));

const PASSWORD = 'a-master-password';
/** The sign-out carries who signs out, so compare without the query. */
const isSignOut = (url: unknown) => String(url).split('?')[0] === LOGOUT;
const LOGOUT = 'https://signer.test/api/v1/users/session/logout';
const PUBKEY = 'ab'.repeat(32);
const originalAdapter = axios.defaults.adapter;
let signerAnswer: () => Promise<any>;
let revoked: unknown[];
let vaultLogoutHangs: boolean;

beforeEach(async () => {
  // The shared menu reads the signer and base domain from the runtime config
  // (@cloistr/ui 0.51+), which a deployment serves as /config.js.
  (window as any).__CLOISTR_CONFIG__ = { signerUrl: 'https://signer.test', baseDomain: 'cloistr.invalid', environment: 'production' };
  vi.clearAllMocks();
  localStorage.clear();
  revoked = [];
  vaultLogoutHangs = false;
  const blob = await vaultCrypto.createInitialEnvelope({
    entries: [{
      id: 'e1', type: 'login', name: 'Private item', fields: { password: 'stored-secret' }, notes: '', favorite: false,
      created_at: '2026-01-01T00:00:00.000Z', updated_at: '2026-01-01T00:00:00.000Z',
    }],
    folders: [],
  }, PASSWORD);
  axios.defaults.adapter = async (c) => {
    if (c.url === '/auth/logout') {
      revoked.push(c.headers.Authorization);
      if (vaultLogoutHangs) return new Promise(() => {});
    }
    return { data: { encrypted_data: blob, version: 1 }, status: 200, statusText: '', headers: {}, config: c };
  };
  vi.stubGlobal('fetch', vi.fn((url: any) =>
    isSignOut(url) ? signerAnswer() : Promise.resolve({ ok: false, status: 404, json: async () => ({}) })));
  localStorage.setItem('vault_token', 'token-1');
  localStorage.setItem('vault_token_saved_at', String(Date.now()));
  localStorage.setItem('vault_user', JSON.stringify({ id: 'a', email: 'a@example.invalid', nostr_pubkey: PUBKEY }));
  window.history.replaceState(null, '', '/');
});

afterEach(() => {
  vi.useRealTimers();
  cleanup();
  document.getElementById('cloistr-signout-notice')?.remove();
  axios.defaults.adapter = originalAdapter;
  delete axios.defaults.headers.common['Authorization'];
  vi.unstubAllGlobals();
});

async function openAndUnlock() {
  render(<BrowserRouter><App /></BrowserRouter>);
  fireEvent.change(await screen.findByLabelText('Master Password'), { target: { value: PASSWORD } });
  fireEvent.click(screen.getByRole('button', { name: 'Unlock Vault' }));
  fireEvent.click(await screen.findByText('Private item', {}, { timeout: 15000 }));
  expect(screen.getByDisplayValue('stored-secret')).toBeTruthy();
  fireEvent.click(document.querySelector('.cloistr-user-menu-trigger')!);
}
// From @cloistr/ui 0.52.2 the signer sign-out is the shared one (see
// services/signerSession.ts), and so is its notice when the signer does not confirm.
const signOutNotice = () => document.getElementById('cloistr-signout-notice')?.textContent ?? null;
const signerCalls = () => vi.mocked(fetch).mock.calls.filter(([u]) => isSignOut(u)).length;

it('clears everything in the same click when neither server ever answers', async () => {
  signerAnswer = () => new Promise(() => {});
  vaultLogoutHangs = true;
  await openAndUnlock();
  vi.useFakeTimers();
  fireEvent.click(await screen.getByRole('menuitem', { name: 'Sign Out' }));

  // No waiting here on purpose.
  expect(screen.queryByText('Private item')).toBeNull();
  expect(screen.queryByDisplayValue('stored-secret')).toBeNull();
  expect(localStorage.getItem('vault_token')).toBeNull();
  expect(window.location.pathname).toBe('/login');
  expect(signerCalls()).toBe(1);
}, 60000);

it.each([
  ['cannot be reached', () => Promise.reject(new TypeError('Failed to fetch'))],
  ['answers 500', () => Promise.resolve({ ok: false, status: 500 })],
])('stays cleared and says so when the signer %s', async (_name, answer) => {
  signerAnswer = answer;
  await openAndUnlock();
  fireEvent.click(screen.getByRole('menuitem', { name: 'Sign Out' }));
  await waitFor(() => expect(signOutNotice()).toContain('did not confirm'));
  expect(screen.queryByText('Private item')).toBeNull();
  expect(signerCalls()).toBe(1);
}, 60000);

it('gives up on a silent signer after five seconds and says so', async () => {
  signerAnswer = () => new Promise(() => {});
  await openAndUnlock();
  vi.useFakeTimers();
  fireEvent.click(screen.getByRole('menuitem', { name: 'Sign Out' }));
  await act(async () => { await vi.advanceTimersByTimeAsync(4900); });
  expect(signOutNotice()).toBeNull();
  await act(async () => { await vi.advanceTimersByTimeAsync(200); });
  expect(signOutNotice()).toContain('did not confirm');
}, 60000);

it('still ends both sessions when all is well', async () => {
  signerAnswer = () => Promise.resolve({ ok: true, status: 200, json: async () => ({ account: PUBKEY }) });
  await openAndUnlock();
  fireEvent.click(screen.getByRole('menuitem', { name: 'Sign Out' }));
  await waitFor(() => expect(revoked).toEqual(['Bearer token-1']));
  expect(signerCalls()).toBe(1);
  // The real package names this person, so the signer cannot end somebody else's session.
  const call = vi.mocked(fetch).mock.calls.find(([u]) => isSignOut(u))!;
  expect(new URL(String(call[0])).searchParams.getAll('account')).toEqual([PUBKEY]);
  expect(signOutNotice()).toBeNull();
  expect(toast.error).not.toHaveBeenCalled();
}, 60000);

it('somebody else has signed in to the signer since: it refuses, and the page says so', async () => {
  signerAnswer = () => Promise.resolve({ ok: false, status: 409, json: async () => ({ code: 'account_mismatch' }) });
  await openAndUnlock();
  fireEvent.click(screen.getByRole('menuitem', { name: 'Sign Out' }));
  await waitFor(() => expect(signOutNotice()).toMatch(/another account/i));
  expect(screen.queryByText('Private item')).toBeNull();
  expect(localStorage.getItem('vault_token')).toBeNull();
}, 60000);

describe('an account with only an email, which the shared menu shows nothing for', () => {
  beforeEach(() => {
    localStorage.setItem('vault_user', JSON.stringify({ id: 'a', email: 'a@example.invalid' }));
  });
  async function openEmailAccount() {
    render(<BrowserRouter><App /></BrowserRouter>);
    fireEvent.change(await screen.findByLabelText('Master Password'), { target: { value: PASSWORD } });
    fireEvent.click(screen.getByRole('button', { name: 'Unlock Vault' }));
    await screen.findByText('Private item', {}, { timeout: 15000 });
    expect(document.querySelector('.cloistr-user-menu-trigger')).toBeNull();
  }

  it('signs out from the open vault, without asking the signer', async () => {
    await openEmailAccount();
    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
    expect(screen.queryByText('Private item')).toBeNull();
    expect(localStorage.getItem('vault_token')).toBeNull();
    expect(window.location.pathname).toBe('/login');
    await waitFor(() => expect(revoked).toEqual(['Bearer token-1']));
    expect(signerCalls()).toBe(0);
  }, 60000);

  it('reaches the settings with the vault still open', async () => {
    await openEmailAccount();
    fireEvent.click(screen.getByRole('link', { name: 'Settings' }));
    await waitFor(() => expect(window.location.pathname).toBe('/settings'));
    expect(screen.queryByLabelText('Master Password')).toBeNull();
  }, 60000);
});

it('an account with a key keeps only the shared menu', async () => {
  await openAndUnlock();
  expect(screen.queryByRole('link', { name: 'Settings' })).toBeNull();
  expect(screen.queryByRole('button', { name: 'Sign out' })).toBeNull();
}, 60000);
