import React, { useState } from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import axios from 'axios';
import { ReauthProvider, useConfirmIdentity } from './ReauthContext';
import { deriveAuthKey } from '../crypto/vault';

let user: any;
vi.mock('./AuthContext', () => ({ useAuth: () => ({ user }) }));
vi.mock('@cloistr/collab-common/config', () => ({ getServiceConfig: () => ({ signerUrl: 'https://signer.test' }) }));

const { disconnect, providerProps } = vi.hoisted(() => ({ disconnect: vi.fn(), providerProps: vi.fn() }));
const signer = { getPublicKey: async () => 'pub', signEvent: vi.fn(async (e: any) => ({ ...e, sig: 'signed' })) };
vi.mock('@cloistr/ui', async () => {
  const { createContext, useContext, useState } = await import('react');
  const Ctx = createContext<any>(null);
  return {
    AuthProvider: ({ children, ...props }: any) => {
      providerProps(props);
      const [s, setS] = useState<any>(null);
      return <Ctx.Provider value={{ signer: s, setS, disconnect }}>{children}</Ctx.Provider>;
    },
    useNostrAuth: () => useContext(Ctx),
    // Like the real one: closes itself the moment it connects, before the
    // signer has reached anyone else.
    LoginModal: ({ onClose }: any) => {
      const { setS } = useContext(Ctx);
      return (
        <>
          <button onClick={() => { onClose(); setTimeout(() => setS(signer), 20); }}>connect</button>
          <button onClick={onClose}>cancel sign-in</button>
        </>
      );
    },
  };
});

function Page() {
  const confirm = useConfirmIdentity();
  const [result, setResult] = useState('none');
  return (
    <>
      <button onClick={async () => setResult(String(await confirm('add_passkey')))}>go</button>
      <p>result: {result}</p>
    </>
  );
}

let methods: string[];
let reauth: (body: any) => any;
const refuse = (status: number, code: string) =>
  Promise.reject({ response: { status, data: { code, message: code } } });

beforeEach(() => {
  vi.clearAllMocks();
  user = { id: 'a', email: 'A@Example.invalid' };
  methods = ['email'];
  reauth = () => ({ proof: 'proof-1' });
  vi.spyOn(axios, 'get').mockImplementation(async () => ({ data: { methods } }));
  vi.spyOn(axios, 'post').mockImplementation(async (url: string, body: any) => {
    if (url === '/auth/reauth/nostr/challenge') return { data: { challenge: 'c1', tag: 'confirm-tag' } };
    return { data: await reauth(body) };
  });
});

const open = () => {
  const view = render(<ReauthProvider><Page /></ReauthProvider>);
  fireEvent.click(screen.getByText('go'));
  return view;
};
const bodies = () => vi.mocked(axios.post).mock.calls.filter(([u]) => u === '/auth/reauth').map(([, b]) => b as any);

it('password: sends the derived key and never the password', async () => {
  open();
  fireEvent.change(await screen.findByLabelText('Master password'), { target: { value: 'hunter22' } });
  fireEvent.click(screen.getByText('Confirm with password'));
  expect(await screen.findByText('result: proof-1', {}, { timeout: 15000 })).toBeTruthy();
  expect(bodies()).toEqual([{ method: 'email', action: 'add_passkey', auth_key: await deriveAuthKey('a@example.invalid', 'hunter22') }]);
  expect(screen.queryByRole('dialog')).toBeNull();
}, 30000);

it('password: an account not yet upgraded is told what to do, and the password is not sent', async () => {
  reauth = () => refuse(409, 'AUTH_UPGRADE_REQUIRED');
  open();
  fireEvent.change(await screen.findByLabelText('Master password'), { target: { value: 'hunter22' } });
  fireEvent.click(screen.getByText('Confirm with password'));
  expect(await screen.findByRole('alert', {}, { timeout: 15000 })).toBeTruthy();
  expect(bodies()).toHaveLength(1);
  expect(JSON.stringify(bodies())).not.toContain('hunter22');
}, 30000);

it('a refusal keeps the dialog open to try again', async () => {
  reauth = () => refuse(403, 'REAUTH_FAILED');
  open();
  fireEvent.change(await screen.findByLabelText('Master password'), { target: { value: 'wrong' } });
  fireEvent.click(screen.getByText('Confirm with password'));
  expect(await screen.findByText(/didn't match this account/, {}, { timeout: 15000 })).toBeTruthy();
  expect(screen.getByText('result: none')).toBeTruthy();
}, 30000);

it('Cloistr sign-in: signs the tagged challenge, keeps nothing, disconnects', async () => {
  methods = ['nostr'];
  open();
  fireEvent.click(await screen.findByText('Use your Cloistr sign-in'));
  expect(screen.queryByLabelText('Master password')).toBeNull();
  fireEvent.click(screen.getByText('connect'));
  expect(await screen.findByText('result: proof-1', {}, { timeout: 5000 })).toBeTruthy();
  expect(JSON.parse(bodies()[0].signed_event)).toMatchObject({ kind: 22242, tags: [['challenge', 'c1'], ['confirm-tag', '1'], ['cloistr-vault-origin', window.location.origin]] });
  expect(bodies()[0].action).toBe('add_passkey');
  expect(providerProps).toHaveBeenCalledWith(expect.objectContaining({ storage: null, autoRestore: false }));
  await waitFor(() => expect(disconnect).toHaveBeenCalledTimes(1));
});

it('Cloistr sign-in: cancelling it goes back to the choices', async () => {
  methods = ['nostr'];
  open();
  fireEvent.click(await screen.findByText('Use your Cloistr sign-in'));
  fireEvent.click(screen.getByText('cancel sign-in'));
  expect(await screen.findByText('Use your Cloistr sign-in', {}, { timeout: 5000 })).toBeTruthy();
});

it('cancelling, or being signed out meanwhile, gives no proof', async () => {
  const view = open();
  fireEvent.click(await screen.findByText('Cancel'));
  expect(await screen.findByText('result: null')).toBeTruthy();

  fireEvent.click(screen.getByText('go'));
  await screen.findByRole('dialog');
  user = null;
  view.rerender(<ReauthProvider><Page /></ReauthProvider>);
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
});
