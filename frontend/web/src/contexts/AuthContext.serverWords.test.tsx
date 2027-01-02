/** The server sends its reason as `message`; the page used to read `error`. */
import React from 'react';
import { renderHook, waitFor } from '@testing-library/react';
import axios from 'axios';
import toast from 'react-hot-toast';
import { MemoryRouter } from 'react-router-dom';
import { AuthProvider, useAuth } from './AuthContext';

vi.mock('react-hot-toast', () => {
  const toast: any = vi.fn();
  toast.success = vi.fn();
  toast.error = vi.fn();
  return { __esModule: true, default: toast };
});

const REASON = 'The reason, in words';
const refused = () => Promise.reject(Object.assign(new Error('Request failed with status code 401'), {
  response: { status: 401, data: { code: 'X', message: REASON } },
}));

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
  (window as any).PublicKeyCredential = function PublicKeyCredential() {};
  vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response('{}', { status: 401 }));
  vi.spyOn(axios, 'post').mockImplementation(refused as any);
  vi.spyOn(axios, 'get').mockImplementation(refused as any);
});
afterEach(() => { vi.restoreAllMocks(); delete (window as any).PublicKeyCredential; });

it.each([
  ['passkey sign-in with an email', (a: any) => a.loginWithWebAuthn('a@example.invalid')],
  ['passkey sign-in', (a: any) => a.loginWithWebAuthnDiscoverable()],
  ['the passkey list', (a: any) => a.listWebAuthnCredentials()],
  ['an address lookup', (a: any) => a.lookupNIP05('a@b.example')],
])('%s: a refusal shows the reason the server gives', async (_what, run) => {
  const { result } = renderHook(() => useAuth(), {
    wrapper: ({ children }: any) => <MemoryRouter><AuthProvider>{children}</AuthProvider></MemoryRouter>,
  });
  await waitFor(() => expect(result.current.loading).toBe(false));
  await waitFor(() => expect(result.current.isWebAuthnAvailable).toBe(true));
  await run(result.current).catch(() => {});
  expect(vi.mocked(toast.error).mock.calls.map((c) => c[0])).toEqual([REASON]);
});

it('passkey sign-in with an email: says what to do when no passkey was used', async () => {
  vi.mocked(axios.post).mockResolvedValue({ data: { publicKey: { challenge: 'AAAA', allowCredentials: [{ type: 'public-key', id: 'AAAA' }] } } });
  const get = vi.fn().mockRejectedValue(new DOMException('See: https://www.w3.org/TR/webauthn-2/', 'NotAllowedError'));
  Object.defineProperty(navigator, 'credentials', { configurable: true, value: { get } });
  try {
    const { result } = renderHook(() => useAuth(), {
      wrapper: ({ children }: any) => <MemoryRouter><AuthProvider>{children}</AuthProvider></MemoryRouter>,
    });
    await waitFor(() => expect(result.current.isWebAuthnAvailable).toBe(true));
    await result.current.loginWithWebAuthn('a@example.invalid').catch(() => {});
    expect(get).toHaveBeenCalledTimes(1);
    expect(vi.mocked(toast.error).mock.calls.map((c) => c[0])).toEqual([
      'No passkey was used. If you have none for this email address, sign in another way.',
    ]);
  } finally {
    delete (navigator as any).credentials;
  }
});
