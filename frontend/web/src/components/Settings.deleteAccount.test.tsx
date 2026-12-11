/**
 * Settings lets a user delete their own account: only after typing DELETE and
 * confirming it's them, and never when they cancel the confirmation.
 */
import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { MemoryRouter, Routes, Route } from 'react-router-dom';
import Settings from './Settings';

const deleteAccount = vi.fn();
const confirmIdentity = vi.fn();

vi.mock('../contexts/AuthContext', () => ({
  useAuth: () => ({
    user: { email: 'a@b.c', auth_method: 'email' },
    sessionMode: 'vault',
    deleteAccount,
    verifyNIP05: vi.fn(),
    lookupNIP05: vi.fn(),
    registerWebAuthnCredential: vi.fn(),
    listWebAuthnCredentials: vi.fn().mockResolvedValue([]),
    deleteWebAuthnCredential: vi.fn(),
    updateWebAuthnCredential: vi.fn(),
    isWebAuthnAvailable: false,
    loading: false,
  }),
}));
vi.mock('../contexts/ReauthContext', () => ({ useConfirmIdentity: () => confirmIdentity }));
vi.mock('../contexts/VaultContext', () => ({
  useVault: () => ({ isLocked: true, enrolledPasskeys: [], enrollPasskeyUnlock: vi.fn(), revokePasskeyUnlock: vi.fn() }),
}));

function renderSettings() {
  render(
    <MemoryRouter initialEntries={['/settings']}>
      <Routes>
        <Route path="/settings" element={<Settings />} />
        <Route path="/login" element={<p>login page</p>} />
      </Routes>
    </MemoryRouter>
  );
  return {
    button: () => screen.getByRole('button', { name: /delete my account/i }),
    type: (text: string) => fireEvent.change(screen.getByLabelText(/to confirm/i), { target: { value: text } }),
  };
}

describe('Delete account', () => {
  beforeEach(() => {
    deleteAccount.mockReset().mockResolvedValue(undefined);
    confirmIdentity.mockReset();
  });

  it('stays disabled until DELETE is typed exactly', () => {
    const ui = renderSettings();
    expect(ui.button()).toBeDisabled();
    ui.type('delete');
    expect(ui.button()).toBeDisabled();
    ui.type('DELETE');
    expect(ui.button()).toBeEnabled();
  });

  it('deletes with the confirmation proof, then goes to sign-in', async () => {
    confirmIdentity.mockResolvedValue('the-proof');
    const ui = renderSettings();
    ui.type('DELETE');
    fireEvent.click(ui.button());
    await waitFor(() => expect(deleteAccount).toHaveBeenCalledWith('the-proof'));
    expect(await screen.findByText('login page')).toBeInTheDocument();
  });

  it('deletes nothing when the confirmation is cancelled', async () => {
    confirmIdentity.mockResolvedValue(null);
    const ui = renderSettings();
    ui.type('DELETE');
    fireEvent.click(ui.button());
    await waitFor(() => expect(confirmIdentity).toHaveBeenCalled());
    expect(deleteAccount).not.toHaveBeenCalled();
    expect(screen.queryByText('login page')).not.toBeInTheDocument();
  });

  it('stays on the page when the deletion fails', async () => {
    confirmIdentity.mockResolvedValue('p');
    deleteAccount.mockRejectedValue(new Error('500'));
    const ui = renderSettings();
    ui.type('DELETE');
    fireEvent.click(ui.button());
    await waitFor(() => expect(deleteAccount).toHaveBeenCalled());
    expect(screen.queryByText('login page')).not.toBeInTheDocument();
    await waitFor(() => expect(ui.button()).toBeEnabled());
  });
});
