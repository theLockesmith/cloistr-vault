import React from 'react';
import { render, screen, fireEvent, cleanup } from '@testing-library/react';
import ImportLossNotice from './ImportLossNotice';

let user: any;
vi.mock('../contexts/AuthContext', () => ({ useAuth: () => ({ user }) }));
const shown = () => screen.queryByText('Check your imported items') !== null;

beforeEach(() => {
  localStorage.clear();
  user = { id: 'alice', created_at: '2026-09-01T00:00:00Z' };
});

it('stays dismissed for that account only, and still shows on the Import page', () => {
  render(<ImportLossNotice dismissible />);
  expect(shown()).toBe(true);
  fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
  expect(shown()).toBe(false);

  cleanup();
  render(<ImportLossNotice dismissible />);
  expect(shown()).toBe(false);

  cleanup();
  render(<ImportLossNotice />);
  expect(shown()).toBe(true);
  expect(screen.queryByRole('button', { name: 'Dismiss' })).toBeNull();

  cleanup();
  user = { id: 'bob', created_at: '2026-09-01T00:00:00Z' };
  render(<ImportLossNotice dismissible />);
  expect(shown()).toBe(true);
});

it('is not shown to accounts created after the fix', () => {
  user = { id: 'carol', created_at: '2030-01-01T00:00:00Z' };
  render(<ImportLossNotice dismissible />);
  expect(shown()).toBe(false);
});

it('is shown when the creation date is unknown, as with a signer session', () => {
  user = { pubkey: 'abc' };
  render(<ImportLossNotice dismissible />);
  expect(shown()).toBe(true);
});
