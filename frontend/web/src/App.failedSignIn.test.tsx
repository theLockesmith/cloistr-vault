/**
 * A sign-in that fails leaves the page as the person had it: same tab, same
 * address. The page used to be taken down while the attempt ran.
 */
import React from 'react';
import { render, screen, fireEvent, waitFor, cleanup } from '@testing-library/react';
import axios, { AxiosError } from 'axios';
import { BrowserRouter } from 'react-router-dom';
import toast from 'react-hot-toast';
import App from './App';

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

const originalAdapter = axios.defaults.adapter;
beforeEach(() => {
  (window as any).__CLOISTR_CONFIG__ = { signerUrl: 'https://signer.test', baseDomain: 'cloistr.invalid', environment: 'production' };
  vi.clearAllMocks();
  localStorage.clear();
  axios.defaults.adapter = async (c) => {
    throw new AxiosError('refused', 'ERR', c as any, null, { data: { message: 'refused' }, status: 401, statusText: '', headers: {}, config: c } as any);
  };
  vi.stubGlobal('fetch', vi.fn(async () => ({ ok: false, status: 401, json: async () => ({}) })));
  vi.stubGlobal('PublicKeyCredential', function () {});
  window.history.replaceState(null, '', '/login');
});
afterEach(() => {
  cleanup();
  axios.defaults.adapter = originalAdapter;
  vi.unstubAllGlobals();
});

it('a refused password sign-in keeps the typed address', async () => {
  const { container } = render(<BrowserRouter><App /></BrowserRouter>);
  await waitFor(() => expect(container.querySelector('input[name=email]')).toBeTruthy());
  fireEvent.change(container.querySelector('input[name=email]')!, { target: { value: 'a@example.invalid' } });
  fireEvent.change(container.querySelector('input[name=password]')!, { target: { value: 'Wrong-password-1' } });
  fireEvent.click(container.querySelector('form button[type=submit]')!);
  await waitFor(() => expect(toast.error).toHaveBeenCalled(), { timeout: 20000 });
  await waitFor(() => expect((container.querySelector('form button[type=submit]') as HTMLButtonElement | null)?.disabled).toBe(false));
  expect((container.querySelector('input[name=email]') as HTMLInputElement).value).toBe('a@example.invalid');
}, 60000);

it('a failed passkey sign-in stays on the passkey tab with the typed address', async () => {
  const { container } = render(<BrowserRouter><App /></BrowserRouter>);
  fireEvent.click(await screen.findByRole('button', { name: 'Passkey' }));
  fireEvent.change(container.querySelector('#passkeyEmail')!, { target: { value: 'a@example.invalid' } });
  fireEvent.click(screen.getByRole('button', { name: 'Sign in with Email + Passkey' }));
  await waitFor(() => expect(toast.error).toHaveBeenCalled());
  await waitFor(() => expect((screen.queryByRole('button', { name: 'Sign in with Email + Passkey' }) as HTMLButtonElement | null)?.disabled).toBe(false));
  expect((container.querySelector('#passkeyEmail') as HTMLInputElement).value).toBe('a@example.invalid');
}, 60000);
