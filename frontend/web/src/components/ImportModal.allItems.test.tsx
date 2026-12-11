/**
 * Import adds its items one after another through a single addEntry. Each add
 * used to start from the vault as it was when the import began, so it
 * overwrote the one before and only the last item survived.
 */
import React, { useEffect } from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { type Mocked } from 'vitest';
import axios from 'axios';
import ImportModal from './ImportModal';
import { VaultProvider, useVault } from '../contexts/VaultContext';
import * as vaultCrypto from '../crypto/vault';

vi.mock('axios');
vi.mock('react-hot-toast', () => {
  const toast: any = vi.fn();
  toast.success = vi.fn();
  toast.error = vi.fn();
  return { __esModule: true, default: toast };
});
vi.mock('../contexts/AuthContext', () => ({
  useAuth: () => ({ token: 'test-token', sessionMode: null }),
}));
const mockedAxios = axios as Mocked<typeof axios>;
const PASSWORD = 'a-master-password';

function Unlocked() {
  const { unlock, isLocked } = useVault();
  useEffect(() => { void unlock(PASSWORD); }, []);
  return isLocked ? null : <ImportModal isOpen onClose={() => {}} />;
}

it('keeps every imported item and the ones already there', async () => {
  const existing = {
    id: 'e1', type: 'login', name: 'already here', fields: {}, notes: '', favorite: false,
    created_at: '2026-01-01T00:00:00.000Z', updated_at: '2026-01-01T00:00:00.000Z',
  };
  const blob = await vaultCrypto.createInitialEnvelope({ entries: [existing], folders: [] }, PASSWORD);
  mockedAxios.get.mockResolvedValue({ data: { encrypted_data: blob, version: 1 } });
  mockedAxios.put.mockImplementation(async (_url, body: any) => ({ data: { version: body.version + 1 } }));

  const { container } = render(<VaultProvider><Unlocked /></VaultProvider>);
  fireEvent.click(await screen.findByRole('button', { name: 'Generic CSV' }, { timeout: 15000 }));
  const csv = 'name,username,password,url,notes\n"one","u","p","",""\n"two","u","p","",""\n"three","u","p","",""\n';
  fireEvent.change(container.querySelector('input[type="file"]')!, {
    target: { files: [new File([csv], 'three.csv', { type: 'text/csv' })] },
  });
  fireEvent.click(await screen.findByRole('button', { name: /^Import 3 items$/ }, { timeout: 15000 }));
  await waitFor(() => expect(screen.getByText('Import complete')).toBeTruthy(), { timeout: 15000 });

  const saved = mockedAxios.put.mock.calls.at(-1)![1] as { encrypted_data: string };
  const vault = await vaultCrypto.unlockWithPassword<any>(saved.encrypted_data, PASSWORD, null);
  expect(vault.data.entries.map((e: any) => e.name)).toEqual(['already here', 'one', 'two', 'three']);
}, 60000);
