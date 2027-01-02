/**
 * The signer does not answer, and somebody signs in with email and password,
 * which does not need it. They get their vault, not the signer's error screen.
 */
import React from 'react';
import { render, screen, fireEvent, waitFor, cleanup, act } from '@testing-library/react';
import axios from 'axios';
import { BrowserRouter } from 'react-router-dom';
import App from './App';

vi.mock('@cloistr/collab-common/config', async (original) => ({
  ...(await original<any>()),
  getServiceConfig: () => ({ signerUrl: 'https://signer.test', relayUrl: 'wss://relay.test' }),
}));

const originalAdapter = axios.defaults.adapter;
const sessionQuestions = () =>
  vi.mocked(fetch).mock.calls.filter(([u]) => String(u).startsWith('https://signer.test/api/v1/session')).length;

beforeEach(() => {
  (window as any).__CLOISTR_CONFIG__ = { signerUrl: 'https://signer.test', baseDomain: 'cloistr.invalid', environment: 'production' };
  localStorage.clear();
  axios.defaults.adapter = async (c) => ({
    data: c.url === '/auth/login' ? { token: 'token-1', user: { id: 'a', email: 'a@example.invalid' } } : {},
    status: 200, statusText: '', headers: {}, config: c,
  });
  vi.stubGlobal('fetch', vi.fn(async () => { throw new TypeError('Failed to fetch'); }));
  window.history.replaceState(null, '', '/login');
});
afterEach(() => {
  cleanup();
  axios.defaults.adapter = originalAdapter;
  delete axios.defaults.headers.common['Authorization'];
  vi.unstubAllGlobals();
});

it('opens the vault after a password sign-in, and does not ask the signer again', async () => {
  const { container } = render(<BrowserRouter><App /></BrowserRouter>);
  await waitFor(() => expect(container.querySelector('input[name=email]')).toBeTruthy(), { timeout: 15000 });
  fireEvent.change(container.querySelector('input[name=email]')!, { target: { value: 'a@example.invalid' } });
  fireEvent.change(container.querySelector('input[name=password]')!, { target: { value: 'Some-password-1' } });
  fireEvent.click(container.querySelector('form button[type=submit]')!);

  await waitFor(() => expect(localStorage.getItem('vault_token')).toBe('token-1'), { timeout: 20000 });
  expect(await screen.findByLabelText('Master Password')).toBeTruthy();

  // Coming back to the tab asks again only while the error stands; an answer
  // now could put the signer's person in place of this one.
  const asked = sessionQuestions();
  expect(asked).toBeGreaterThan(0);
  act(() => { document.dispatchEvent(new Event('visibilitychange')); });
  await act(async () => { await new Promise((r) => setTimeout(r, 600)); });
  expect(sessionQuestions()).toBe(asked);
}, 60000);

/**
 * The signer is asked again when the person comes back to the tab. They sign
 * in, and only then does it answer.
 */
describe.each([
  ['with somebody else', false],
  ['with an error', true],
])('a late answer of the signer, %s', (_name, fails) => {
  const key = 'b'.repeat(64);
  let release: () => void;
  async function askedAgain() {
    const { container } = render(<BrowserRouter><App /></BrowserRouter>);
    await waitFor(() => expect(container.querySelector('input[name=email]')).toBeTruthy(), { timeout: 15000 });
    const gate = new Promise<void>((resolve) => { release = resolve; });
    vi.stubGlobal('fetch', vi.fn(async (u: any) => {
      await gate;
      if (fails) throw new TypeError('Failed to fetch');
      const body = String(u).includes('/session') ? { authenticated: true }
        : String(u).includes('/users/me') ? { pubkey: key, display_name: 'Somebody Else' } : [];
      return new Response(JSON.stringify(body), { status: 200 });
    }));
    act(() => { document.dispatchEvent(new Event('visibilitychange')); });
    await waitFor(() => expect(sessionQuestions()).toBe(1));
    return container;
  }
  // Long enough for all its attempts.
  const answer = async () => {
    release();
    await act(async () => { await new Promise((r) => setTimeout(r, 4000)); });
  };
  const signIn = (container: HTMLElement) => {
    fireEvent.change(container.querySelector('input[name=email]')!, { target: { value: 'a@example.invalid' } });
    fireEvent.change(container.querySelector('input[name=password]')!, { target: { value: 'Some-password-1' } });
    fireEvent.click(container.querySelector('form button[type=submit]')!);
  };
  const isStillTheirs = () => {
    expect(screen.getByLabelText('Master Password')).toBeTruthy();
    expect(screen.getByText('a@example.invalid')).toBeTruthy();
    expect(localStorage.getItem('vault_session_mode')).toBeNull();
    expect(axios.defaults.headers.common['Authorization']).toBe('Bearer token-1');
  };

  it('changes nothing after a sign-in', async () => {
    const container = await askedAgain();
    signIn(container);
    await screen.findByLabelText('Master Password', {}, { timeout: 20000 });
    await answer();
    isStillTheirs();
  }, 60000);

  it('changes nothing while the sign-in is still under way', async () => {
    const container = await askedAgain();
    let finish!: () => void;
    const held = new Promise<void>((resolve) => { finish = resolve; });
    const normal = axios.defaults.adapter as any;
    let sent = false;
    axios.defaults.adapter = async (c) => {
      if (c.url === '/auth/login') { sent = true; await held; }
      return normal(c);
    };
    signIn(container);
    await waitFor(() => expect(sent).toBe(true), { timeout: 20000 });
    await answer();
    expect(window.location.pathname).toBe('/login');
    finish();
    await screen.findByLabelText('Master Password');
    isStillTheirs();
  }, 60000);

  it('changes nothing after signing in and out again', async () => {
    const container = await askedAgain();
    signIn(container);
    await screen.findByLabelText('Master Password', {}, { timeout: 20000 });
    fireEvent.click(screen.getByRole('button', { name: 'Sign out and use a different account' }));
    await answer();
    expect(window.location.pathname).toBe('/login');
    expect(localStorage.getItem('vault_session_mode')).toBeNull();
  }, 60000);
});
