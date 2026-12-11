import React, { ReactNode } from 'react';
import { renderHook, act } from '@testing-library/react';
import { type Mocked } from 'vitest';
import axios from 'axios';
import { VaultProvider, useVault } from './VaultContext';

vi.mock('axios');
vi.mock('react-hot-toast', () => {
  const toast: any = vi.fn();
  toast.success = vi.fn();
  toast.error = vi.fn();
  return { __esModule: true, default: toast };
});
vi.mock('./AuthContext', () => ({ useAuth: () => ({ token: 'test-token', sessionMode: null }) }));

const mockedAxios = axios as Mocked<typeof axios>;
const wrapper = ({ children }: { children: ReactNode }) => <VaultProvider>{children}</VaultProvider>;
let stored: string;

beforeEach(() => {
  vi.clearAllMocks();
  mockedAxios.get.mockImplementation(async () => ({ data: { encrypted_data: stored, version: 1 } }));
  mockedAxios.put.mockImplementation(async (_url, body: any) => {
    stored = body.encrypted_data;
    return { data: { version: body.version + 1 } };
  });
});

const ITEM = { type: 'login' as const, name: 'first', fields: {}, notes: '', favorite: false };

it.each([['an account already holding []', btoa('[]')], ['a new account', '']])(
  '%s opens empty, saves an item and has it after a reload', async (_name, blob) => {
    stored = blob;
    const first = renderHook(() => useVault(), { wrapper });
    await act(async () => { expect(await first.result.current.unlock('a-password')).toBe(true); });
    expect(first.result.current.vaultData).toEqual({ entries: [], folders: [] });
    expect(mockedAxios.put).not.toHaveBeenCalled();
    await act(async () => { await first.result.current.addEntry(ITEM); });
    first.unmount();

    const second = renderHook(() => useVault(), { wrapper });
    await act(async () => { expect(await second.result.current.unlock('a-password')).toBe(true); });
    expect(second.result.current.vaultData?.entries.map((e) => e.name)).toEqual(['first']);
  }, 60000);

it.each([
  btoa('[ ]'), btoa('[]\n'), btoa('{}'), btoa('null'), btoa('[1]'), '[]', 'W10', ' W10=', btoa('{"v":2,"ct":"cut off'), 'garbage',
])('refuses %j and never overwrites it', async (blob) => {
  stored = blob;
  const { result } = renderHook(() => useVault(), { wrapper });
  await act(async () => { expect(await result.current.unlock('a-password')).toBe(false); });
  expect(result.current.isLocked).toBe(true);
  await expect(result.current.addEntry(ITEM)).rejects.toThrow(/locked/i);
  expect(mockedAxios.put).not.toHaveBeenCalled();
  expect(stored).toBe(blob);
}, 60000);
