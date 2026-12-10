import React, { ReactNode } from 'react';
import { useNavigate } from 'react-router-dom';
import { Header, Footer } from '@cloistr/ui';
import { getServiceConfig } from '@cloistr/collab-common/config';
import { useAuth } from '../contexts/AuthContext';
import { endSignerSession } from '../services/signerSession';

interface LayoutProps {
  children: ReactNode;
}

export default function Layout({ children }: LayoutProps) {
  const { user, logout } = useAuth();
  const navigate = useNavigate();

  const isAuthenticated = user !== null;
  // Prefer nostr_pubkey / pubkey field for the Header user-menu display.
  const pubkey = user?.nostr_pubkey ?? user?.pubkey ?? undefined;

  // The shared menu's Sign Out asks the signer first and calls onLogout only
  // once it has answered, which left decrypted items on screen meanwhile. Take
  // the click before the menu does: clear the page, then tell the signer.
  const signOutFirst = (e: React.MouseEvent) => {
    if (!(e.target as Element).closest('.cloistr-user-menu-logout')) return;
    e.stopPropagation();
    void logout();
    void endSignerSession(getServiceConfig().signerUrl);
  };

  return (
    <div className="min-h-dvh bg-cloistr-bg flex flex-col">
      {/* Shared Cloistr Header: app-switcher, theme toggle, wordmark, user menu */}
      {/* display: contents keeps the header sticky against the page. */}
      <div style={{ display: 'contents' }} onClickCapture={signOutFirst}>
      <Header
        activeServiceId="vault"
        settingsUrl="/settings"
        signerUrl={getServiceConfig().signerUrl}
        auth={{
          authenticated: isAuthenticated,
          pubkey,
          // onSignIn navigates to vault's own login page — no shared modal needed.
          onSignIn: () => navigate('/login'),
          onLogout: logout,
        }}
      />
      </div>

      {/* Main content */}
      <main className="flex-1 max-w-7xl w-full mx-auto px-4 sm:px-6 lg:px-8 py-8">
        {children}
      </main>

      {/* Shared Cloistr Footer */}
      <Footer
        copyrightHolder="Cloistr"
        copyrightYear={2024}
        links={[
          { label: 'Privacy', href: 'https://cloistr.xyz/privacy', external: true },
          { label: 'Terms', href: 'https://cloistr.xyz/terms', external: true },
        ]}
      />
    </div>
  );
}
