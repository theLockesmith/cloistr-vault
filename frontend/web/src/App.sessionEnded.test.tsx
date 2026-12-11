/**
 * What the app does when the server ends the vault session, run end to end
 * against a fake server: real contexts, real encryption, real axios.
 */
import React from 'react';
import { render, screen, act, waitFor, cleanup, fireEvent, within } from '@testing-library/react';
import axios, { AxiosError, type InternalAxiosRequestConfig } from 'axios';
import { BrowserRouter } from 'react-router-dom';
import toast from 'react-hot-toast';
import App from './App';
import * as vaultCrypto from './crypto/vault';

vi.mock('@cloistr/ui', () => ({
  AuthProvider: ({ children }: any) => <>{children}</>,
  Header: ({ auth }: any) =>
    auth.authenticated ? <button onClick={auth.onLogout}>Log out</button> : null,
  Footer: () => null,
  SignerRecovery: () => <p>signer recovery</p>,
  withSignerRetry: (fn: any) => fn(),
  isRetryableSignerError: () => false,
}));
vi.mock('@cloistr/collab-common/config', () => ({
  getServiceConfig: () => ({ signerUrl: 'https://signer.test' }),
}));
vi.mock('react-hot-toast', () => {
  const toast: any = vi.fn();
  toast.success = vi.fn();
  toast.error = vi.fn();
  return { __esModule: true, default: toast };
});
const PRF_OUTPUT = new Uint8Array(32).fill(7);
vi.mock('./crypto/prf', async (original) => ({
  ...(await original<any>()),
  evaluatePrf: async () => ({ credentialId: 'cred-1', prfOutput: new Uint8Array(32).fill(7) }),
}));

const PASSWORD = 'a-master-password';
const TYPED = 'typed-but-not-saved';
const ALICE = { id: 'alice', email: 'alice@example.invalid' };
const BOB = { id: 'bob', email: 'bob@example.invalid' };
const ENTRY = {
  id: 'e1', type: 'login', name: 'Existing item', fields: { password: 'stored-secret' }, notes: '',
  created_at: '2026-01-01T00:00:00.000Z', updated_at: '2026-01-01T00:00:00.000Z', favorite: false,
};

type Reply = { status: number; data?: unknown } | 'network-error';
const ENDED: Reply = { status: 401, data: { code: 'AUTH_INVALID', message: 'Invalid or expired token' } };

let blobs: Record<string, string | null>;
let nextLogin: { token: string; user: typeof ALICE };
/** Returns a reply to override the normal one, or undefined. */
let intercept: (c: InternalAxiosRequestConfig) => Reply | undefined;
let puts: number;
const tokens: Record<string, string> = {};

function reply(c: InternalAxiosRequestConfig): Reply {
  const forced = intercept(c);
  if (forced) return forced;
  if (c.url === '/auth/login') {
    tokens[nextLogin.token] = nextLogin.user.id;
    return { status: 200, data: nextLogin };
  }
  if (c.url === '/auth/logout') return { status: 200 };
  const who = tokens[String(c.headers.Authorization ?? '').replace('Bearer ', '')];
  if (!who) return ENDED;
  if (c.url === '/vault' && c.method === 'get') {
    return { status: 200, data: { encrypted_data: blobs[who], version: 1 } };
  }
  if (c.url === '/vault') {
    puts++;
    blobs[who] = JSON.parse(c.data).encrypted_data;
    return { status: 200, data: { version: 2 } };
  }
  if (c.url === '/user/webauthn/credentials') return { status: 200, data: { credentials: [] } };
  return { status: 404 };
}

const originalAdapter = axios.defaults.adapter;

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
  sessionStorage.clear();
  for (const t of Object.keys(tokens)) delete tokens[t];
  tokens['token-1'] = 'alice';
  blobs = { alice: null, bob: null };
  nextLogin = { token: 'token-2', user: ALICE };
  intercept = () => undefined;
  puts = 0;
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: false, status: 401 }));
  axios.defaults.adapter = async (c) => {
    const r = reply(c);
    if (r === 'network-error') throw new AxiosError('Network Error', 'ERR_NETWORK', c);
    const response = { data: r.data, status: r.status, statusText: '', headers: {}, config: c };
    if (r.status >= 400) throw new AxiosError('failed', 'ERR', c, null, response);
    return response;
  };
});

afterEach(() => {
  cleanup();
  axios.defaults.adapter = originalAdapter;
  delete axios.defaults.headers.common['Authorization'];
  vi.unstubAllGlobals();
});

function openApp(path = '/') {
  localStorage.setItem('vault_token', 'token-1');
  localStorage.setItem('vault_user', JSON.stringify(ALICE));
  window.history.replaceState(null, '', path);
  render(<BrowserRouter><App /></BrowserRouter>);
}

const type = (field: Element, value: string) => fireEvent.change(field, { target: { value } });

async function unlock() {
  type(await screen.findByLabelText('Master Password'), PASSWORD);
  fireEvent.click(screen.getByRole('button', { name: 'Unlock Vault' }));
  await waitFor(() => expect(screen.queryByText('Unlock Your Vault')).toBeNull(), { timeout: 15000 });
}

async function signIn() {
  await screen.findByText('Welcome to Cloistr Vault');
  type(document.querySelector('input[name=email]')!, nextLogin.user.email);
  type(document.querySelector('input[type=password]')!, PASSWORD);
  fireEvent.click(document.querySelector('button[type=submit]')!);
  await waitFor(() => expect(window.location.pathname).not.toBe('/login'), { timeout: 15000 });
}

async function typeNewItem() {
  fireEvent.click(await screen.findByRole('button', { name: 'Add' }));
  type(screen.getByPlaceholderText('e.g., GitHub'), 'New item');
  type(screen.getByPlaceholderText('Password'), TYPED);
}

const endSession = () => { for (const t of Object.keys(tokens)) delete tokens[t]; };
/** Any request the page might make in the background. */
const backgroundRequest = () => act(async () => { await axios.get('/vault').catch(() => {}); });
const everythingStored = () => JSON.stringify([{ ...localStorage }, { ...sessionStorage }]);

describe('when the server ends the session', () => {
  it('shows why, clears decrypted data, and returns to the same page after sign-in', async () => {
    openApp('/settings');
    await unlock();
    endSession();
    // Several at once: only one sign-out, no loop.
    await act(async () => {
      await Promise.allSettled([axios.get('/vault'), axios.get('/vault'), axios.get('/vault')]);
    });

    expect(await screen.findByText('You were signed out')).toBeTruthy();
    expect(window.location.pathname).toBe('/login');
    expect(localStorage.getItem('vault_token')).toBeNull();
    expect(screen.queryByText(/unsaved item/)).toBeNull();

    await signIn();
    expect(window.location.pathname).toBe('/settings');
    // Signing in is not unlocking: the old key is gone.
    expect(await screen.findByText('Unlock Your Vault')).toBeTruthy();
  }, 60000);

  it('keeps an item whose save hit the ended session, encrypted, and reopens it', async () => {
    openApp();
    await unlock();
    await typeNewItem();
    endSession();
    fireEvent.click(screen.getByRole('button', { name: 'Add Item' }));

    expect(await screen.findByText('You were signed out')).toBeTruthy();
    expect(await screen.findByText(/unsaved item is kept, encrypted/)).toBeTruthy();
    expect(document.body.innerHTML).not.toContain(TYPED);
    expect(screen.queryByDisplayValue(TYPED)).toBeNull();
    expect(everythingStored()).not.toContain(TYPED);
    const leaving = new Event('beforeunload', { cancelable: true });
    window.dispatchEvent(leaving);
    expect(leaving.defaultPrevented).toBe(true);

    await signIn();
    expect(screen.queryByDisplayValue(TYPED)).toBeNull();
    await unlock();
    expect(await screen.findByDisplayValue(TYPED, {}, { timeout: 15000 })).toBeTruthy();
    expect(screen.getByDisplayValue('New item')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: 'Add Item' }));
    await waitFor(() => expect(screen.queryByDisplayValue(TYPED)).toBeNull());
    expect(puts).toBe(1);
    const saved = await vaultCrypto.unlockWithPassword<any>(blobs.alice, PASSWORD, null);
    expect(saved.data.entries[0].fields.password).toBe(TYPED);
  }, 60000);

  it('keeps an edit when another request finds the session ended, and a passkey restores it', async () => {
    const vault = await vaultCrypto.unlockWithPassword<any>(null, PASSWORD, { entries: [ENTRY], folders: [] });
    blobs.alice = vaultCrypto.serialize(
      await vaultCrypto.enrollPasskey(vault, 'cred-1', vaultCrypto.newPrfSalt(), PRF_OUTPUT)
    );
    openApp();
    await unlock();
    fireEvent.click(await screen.findByText('Existing item'));
    fireEvent.click(screen.getByRole('button', { name: 'Edit' }));
    const form = within(document.querySelector('form')!);
    type(form.getByPlaceholderText('Optional notes...'), TYPED);
    fireEvent.click(screen.getByRole('button', { name: 'Custom' }));
    fireEvent.click(screen.getByRole('button', { name: 'Add field' }));
    type(screen.getByPlaceholderText('Value'), 'no-label-yet');
    endSession();
    await backgroundRequest();

    expect(await screen.findByText(/unsaved item is kept, encrypted/)).toBeTruthy();
    expect(document.body.innerHTML).not.toContain('stored-secret');

    await signIn();
    fireEvent.click(await screen.findByRole('button', { name: /passkey/i }));
    expect(await screen.findByText('Edit Item')).toBeTruthy();
    expect(screen.getByDisplayValue(TYPED)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Custom' }));
    expect(screen.getByDisplayValue('no-label-yet')).toBeTruthy();
  }, 60000);

  it('does not hand the draft to a different account, or tell them about it', async () => {
    openApp();
    await unlock();
    await typeNewItem();
    endSession();
    await backgroundRequest();
    await screen.findByText(/unsaved item is kept, encrypted/);

    nextLogin = { token: 'token-bob', user: BOB };
    await signIn();
    await unlock(); // the same master password, so only the account differs
    expect(await screen.findByText('Your vault is empty')).toBeTruthy();
    expect(screen.queryByDisplayValue(TYPED)).toBeNull();

    endSession();
    await backgroundRequest();
    expect(await screen.findByText('You were signed out')).toBeTruthy();
    expect(screen.queryByText(/unsaved item/)).toBeNull();

    // Its owner can still come back for it.
    nextLogin = { token: 'token-3', user: ALICE };
    await signIn();
    await unlock();
    expect(await screen.findByDisplayValue(TYPED, {}, { timeout: 15000 })).toBeTruthy();
  }, 60000);

  it('restores the draft even if the owner unlocks before it is encrypted', async () => {
    const vault = await vaultCrypto.unlockWithPassword<any>(null, PASSWORD, { entries: [], folders: [] });
    blobs.alice = vaultCrypto.serialize(vault);
    openApp();
    await unlock();
    await typeNewItem();

    let release = () => {};
    const gate = new Promise<void>((resolve) => { release = resolve; });
    const encrypt = crypto.subtle.encrypt.bind(crypto.subtle);
    const slow = vi.spyOn(crypto.subtle, 'encrypt').mockImplementation(async (...args: any) => {
      await gate;
      return (encrypt as any)(...args);
    });
    try {
      endSession();
      await backgroundRequest();
      await signIn();
      await unlock();
      expect(slow).toHaveBeenCalledTimes(1);
      expect(screen.queryByDisplayValue(TYPED)).toBeNull();
      await act(async () => release());
      expect(await screen.findByDisplayValue(TYPED, {}, { timeout: 15000 })).toBeTruthy();
    } finally {
      release();
      slow.mockRestore();
    }
  }, 60000);

  it('ignores a late 401 for the previous session', async () => {
    openApp();
    await screen.findByText('Unlock Your Vault');
    endSession();
    await backgroundRequest();
    await signIn();
    await act(async () => {
      await axios.get('/vault', { headers: { Authorization: 'Bearer token-1' } }).catch(() => {});
    });
    expect(localStorage.getItem('vault_token')).toBe('token-2');
    expect(window.location.pathname).toBe('/');
  }, 60000);

  it("leaves another tab's newer session in storage", async () => {
    openApp();
    await screen.findByText('Unlock Your Vault');
    localStorage.setItem('vault_token', 'other-tab');
    endSession();
    await backgroundRequest();
    expect(await screen.findByText('You were signed out')).toBeTruthy();
    expect(localStorage.getItem('vault_token')).toBe('other-tab');
  });
});

describe('what does not sign the user out', () => {
  const cases: Array<[string, string, Reply]> = [
    ['a 403', '/vault', { status: 403, data: { code: 'FORBIDDEN' } }],
    ['a 500', '/vault', { status: 500 }],
    ['a 503', '/vault', { status: 503, data: { code: 'SERVICE_UNAVAILABLE' } }],
    ['a network failure', '/vault', 'network-error'],
    ['a 401 that is not from the session check', '/vault', { status: 401, data: 'proxy says no' }],
    ['a 401 from an /auth/ endpoint', '/auth/recover', ENDED],
  ];
  it.each(cases)('%s', async (_name, url, forced) => {
    openApp();
    await screen.findByText('Unlock Your Vault');
    intercept = (c) => (c.url === url ? forced : undefined);
    await act(async () => { await axios.get(url).catch(() => {}); });
    expect(screen.getByText('Unlock Your Vault')).toBeTruthy();
    expect(localStorage.getItem('vault_token')).toBe('token-1');
  });

  it('a wrong master password', async () => {
    const vault = await vaultCrypto.unlockWithPassword<any>(null, 'another password', { entries: [], folders: [] });
    blobs.alice = vaultCrypto.serialize(vault);
    openApp();
    type(await screen.findByLabelText('Master Password'), PASSWORD);
    fireEvent.click(screen.getByRole('button', { name: 'Unlock Vault' }));
    expect(await screen.findByText('Invalid master password', {}, { timeout: 15000 })).toBeTruthy();
    expect(localStorage.getItem('vault_token')).toBe('token-1');
  }, 60000);
});

it('a failed save leaves the form open with what was typed', async () => {
  openApp();
  await unlock();
  await typeNewItem();
  intercept = (c) => (c.method === 'put' ? { status: 500 } : undefined);
  fireEvent.click(screen.getByRole('button', { name: 'Add Item' }));
  await waitFor(() => expect(toast.error).toHaveBeenCalledWith(expect.stringContaining('Could not save')));
  expect(screen.getByDisplayValue(TYPED)).toBeTruthy();
}, 60000);

it('logging out locks the vault, so the next account does not see it', async () => {
  const vault = await vaultCrypto.unlockWithPassword<any>(null, PASSWORD, { entries: [ENTRY], folders: [] });
  blobs.alice = vaultCrypto.serialize(vault);
  openApp();
  await unlock();
  await screen.findByText('Existing item');
  fireEvent.click(screen.getByRole('button', { name: 'Log out' }));
  await screen.findByText('Welcome to Cloistr Vault');
  expect(screen.queryByText('You were signed out')).toBeNull();

  nextLogin = { token: 'token-bob', user: BOB };
  await signIn();
  expect(await screen.findByText('Unlock Your Vault')).toBeTruthy();
  expect(screen.queryByText('Existing item')).toBeNull();
}, 60000);
