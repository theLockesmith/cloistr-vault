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
const accountDeletionImpact = vi.fn();
const NONE = { teams: [], shared_folders: [] };

vi.mock('../contexts/AuthContext', () => ({
  useAuth: () => ({
    user: { email: 'a@b.c', auth_method: 'email' },
    sessionMode: 'vault',
    deleteAccount,
    accountDeletionImpact,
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
    accountDeletionImpact.mockReset().mockResolvedValue(NONE);
  });

  it('stays disabled until DELETE is typed exactly', async () => {
    const ui = renderSettings();
    expect(ui.button()).toBeDisabled();
    ui.type('delete');
    expect(ui.button()).toBeDisabled();
    ui.type('DELETE');
    await waitFor(() => expect(ui.button()).toBeEnabled());
  });

  it('deletes with the confirmation proof, then goes to sign-in', async () => {
    confirmIdentity.mockResolvedValue('the-proof');
    const ui = renderSettings();
    ui.type('DELETE');
    await waitFor(() => expect(ui.button()).toBeEnabled());
    fireEvent.click(ui.button());
    await waitFor(() =>
      expect(deleteAccount).toHaveBeenCalledWith('the-proof', { acknowledged_teams: [], acknowledged_shared_folders: [] })
    );
    expect(await screen.findByText('login page')).toBeInTheDocument();
  });

  it('deletes nothing when the confirmation is cancelled', async () => {
    confirmIdentity.mockResolvedValue(null);
    const ui = renderSettings();
    ui.type('DELETE');
    await waitFor(() => expect(ui.button()).toBeEnabled());
    fireEvent.click(ui.button());
    await waitFor(() => expect(confirmIdentity).toHaveBeenCalledWith('delete_account'));
    expect(deleteAccount).not.toHaveBeenCalled();
    expect(screen.queryByText('login page')).not.toBeInTheDocument();
  });

  it('stays on the page when the deletion fails', async () => {
    confirmIdentity.mockResolvedValue('p');
    deleteAccount.mockRejectedValue(new Error('500'));
    const ui = renderSettings();
    ui.type('DELETE');
    await waitFor(() => expect(ui.button()).toBeEnabled());
    fireEvent.click(ui.button());
    await waitFor(() => expect(deleteAccount).toHaveBeenCalled());
    expect(screen.queryByText('login page')).not.toBeInTheDocument();
    await waitFor(() => expect(ui.button()).toBeEnabled());
  });

  it('names what other people lose and needs that acknowledged too', async () => {
    accountDeletionImpact.mockResolvedValue({
      teams: [{ id: 't1', name: 'Family', other_members: 3, shared_folders: 2 }],
      shared_folders: [{ id: 's1', folder_name: 'For a friend', other_people: 1 }],
    });
    confirmIdentity.mockResolvedValue('the-proof');
    const ui = renderSettings();
    ui.type('DELETE');
    const list = await screen.findByTestId('deletion-impact');
    expect(list.textContent).toContain('Family');
    expect(list.textContent).toContain('3 other members');
    expect(list.textContent).toContain('2 folders');
    expect(list.textContent).toContain('For a friend');
    expect(list.textContent).toContain('1 person loses access');
    expect(ui.button()).toBeDisabled();

    fireEvent.click(screen.getByRole('checkbox', { name: /removed for everyone/i }));
    fireEvent.click(ui.button());
    await waitFor(() =>
      expect(deleteAccount).toHaveBeenCalledWith('the-proof', { acknowledged_teams: ['t1'], acknowledged_shared_folders: ['s1'] })
    );
  });

  it('shows the new list and asks again when the server reports more', async () => {
    confirmIdentity.mockResolvedValue('p');
    const more = { teams: [{ id: 't9', name: 'New team', other_members: 1, shared_folders: 0 }], shared_folders: [] };
    deleteAccount.mockRejectedValue({ response: { status: 409, data: { code: 'ACKNOWLEDGE_SHARED_LOSS', impact: more } } });
    const ui = renderSettings();
    ui.type('DELETE');
    await waitFor(() => expect(ui.button()).toBeEnabled());
    fireEvent.click(ui.button());
    expect((await screen.findByTestId('deletion-impact')).textContent).toContain('New team');
    expect(ui.button()).toBeDisabled();
    expect(screen.queryByText('login page')).not.toBeInTheDocument();
  });
});
