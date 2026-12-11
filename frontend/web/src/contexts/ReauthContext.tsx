import React, { createContext, useCallback, useContext, useEffect, useRef, useState, ReactNode } from 'react';
import { AuthProvider as NostrAuthProvider, LoginModal, useNostrAuth } from '@cloistr/ui';
import { getServiceConfig } from '@cloistr/collab-common/config';
import { Fingerprint, Key, ShieldCheck } from 'lucide-react';
import { useAuth } from './AuthContext';
import {
  EventSigner, ReauthAction, ReauthMethod, proveWithNostr, proveWithPasskey, proveWithPassword, reauthMethods,
} from '../services/reauth';

/**
 * Asks the user to confirm it's them, for one action. Resolves to a proof that
 * works only for that action, or null if they cancel.
 */
type ConfirmIdentity = (action: ReauthAction) => Promise<string | null>;

const ReauthContext = createContext<ConfirmIdentity | undefined>(undefined);

export function ReauthProvider({ children }: { children: ReactNode }) {
  const { user } = useAuth();
  const [action, setAction] = useState<ReauthAction | null>(null);
  const resolveRef = useRef<((proof: string | null) => void) | null>(null);

  const finish = useCallback((proof: string | null) => {
    resolveRef.current?.(proof);
    resolveRef.current = null;
    setAction(null);
  }, []);

  const confirmIdentity = useCallback<ConfirmIdentity>((next) => {
    resolveRef.current?.(null);
    setAction(next);
    return new Promise((resolve) => { resolveRef.current = resolve; });
  }, []);

  // Signed out while the dialog was open: there is nothing left to confirm.
  useEffect(() => {
    if (!user) finish(null);
  }, [user, finish]);

  return (
    <ReauthContext.Provider value={confirmIdentity}>
      {children}
      {action && user && <ReauthDialog email={user.email} action={action} onDone={finish} />}
    </ReauthContext.Provider>
  );
}

export function useConfirmIdentity(): ConfirmIdentity {
  const confirm = useContext(ReauthContext);
  if (!confirm) throw new Error('useConfirmIdentity must be used within a ReauthProvider');
  return confirm;
}

function ReauthDialog({ email, action, onDone }: {
  email?: string;
  action: ReauthAction;
  onDone: (proof: string | null) => void;
}) {
  const [methods, setMethods] = useState<ReauthMethod[] | null>(null);
  const [password, setPassword] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [signerOpen, setSignerOpen] = useState(false);
  const closeSigner = useCallback(() => setSignerOpen(false), []);

  useEffect(() => {
    let current = true;
    reauthMethods().then(
      (m) => { if (current) setMethods(m); },
      () => { if (current) setError('Could not load your sign-in methods. Close this and try again.'); },
    );
    return () => { current = false; };
  }, []);

  const attempt = async (prove: () => Promise<string>) => {
    setBusy(true);
    setError('');
    try {
      onDone(await prove());
    } catch (e: any) {
      if (e?.response?.data?.code === 'REAUTH_FAILED') {
        setError("That didn't match this account. Try again.");
      } else if (e?.name === 'NotAllowedError') {
        setError('The passkey request was cancelled.');
      } else {
        setError(e?.response?.data?.message || e?.message || 'Something went wrong. Try again.');
      }
      setSignerOpen(false);
      setPassword('');
      setBusy(false);
    }
  };

  if (signerOpen) {
    return (
      // Its own provider, with no storage: the connection is used for this one
      // signature and must not be left behind in the browser.
      <NostrAuthProvider storage={null} autoRestore={false}>
        <SignerConfirm
          onSigner={(signer) => attempt(() => proveWithNostr(signer, action))}
          onClose={closeSigner}
        />
      </NostrAuthProvider>
    );
  }

  const extension = (window as any).nostr as EventSigner | undefined;
  const has = (m: ReauthMethod) => methods?.includes(m);

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center p-4 bg-black/50">
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby="reauth-title"
        className="bg-cloistr-bg-elevated rounded-lg shadow-xl w-full max-w-md p-6 space-y-4 text-cloistr-text"
        onKeyDown={(e) => { if (e.key === 'Escape') onDone(null); }}
      >
        <div className="flex items-center gap-2">
          <ShieldCheck className="h-5 w-5 text-cloistr-primary-text" aria-hidden="true" />
          <h2 id="reauth-title" className="text-lg font-semibold">Confirm it's you</h2>
        </div>
        <p className="text-sm text-cloistr-text-muted">
          {action === 'delete_account'
            ? 'This deletes your account, so confirm with a method you already use.'
            : 'This changes how you sign in, so confirm with a method you already use.'}
        </p>
        {!methods && !error && <p className="text-sm">Loading…</p>}

        {has('email') && email && (
          <form
            className="space-y-2"
            onSubmit={(e) => { e.preventDefault(); void attempt(() => proveWithPassword(email, password, action)); }}
          >
            <label htmlFor="reauth-password" className="text-sm font-medium">Master password</label>
            <input
              id="reauth-password"
              type="password"
              autoComplete="current-password"
              autoFocus
              className="input w-full"
              value={password}
              disabled={busy}
              onChange={(e) => setPassword(e.target.value)}
            />
            <button type="submit" className="btn-primary w-full" style={{ minHeight: '44px' }} disabled={busy || !password}>
              {busy ? 'Checking…' : 'Confirm with password'}
            </button>
          </form>
        )}
        {has('passkey') && (
          <button type="button" className="btn-outline w-full" style={{ minHeight: '44px' }} disabled={busy} onClick={() => attempt(() => proveWithPasskey(action))}>
            <Fingerprint className="h-4 w-4 mr-2" aria-hidden="true" /> Use a passkey you already have
          </button>
        )}
        {has('nostr') && extension && (
          <button type="button" className="btn-outline w-full" style={{ minHeight: '44px' }} disabled={busy} onClick={() => attempt(() => proveWithNostr(extension, action))}>
            <Key className="h-4 w-4 mr-2" aria-hidden="true" /> Use your browser extension
          </button>
        )}
        {has('nostr') && (
          <button type="button" className="btn-outline w-full" style={{ minHeight: '44px' }} disabled={busy} onClick={() => { setError(''); setSignerOpen(true); }}>
            <Key className="h-4 w-4 mr-2" aria-hidden="true" /> Use your Cloistr sign-in
          </button>
        )}

        {error && <p role="alert" className="text-sm text-cloistr-error">{error}</p>}
        <button type="button" className="btn-outline w-full" style={{ minHeight: '44px' }} onClick={() => onDone(null)}>
          Cancel
        </button>
      </div>
    </div>
  );
}

/** The shared Cloistr sign-in, used only to get one event signed. */
function SignerConfirm({ onSigner, onClose }: { onSigner: (s: EventSigner) => Promise<void>; onClose: () => void }) {
  const { signer, disconnect } = useNostrAuth();
  const [closing, setClosing] = useState(false);
  const used = useRef(false);

  useEffect(() => {
    if (!signer || used.current) return;
    used.current = true;
    void onSigner(signer).finally(() => disconnect());
  }, [signer, onSigner, disconnect]);

  // LoginModal closes both when cancelled and the moment it connects, just
  // before the signer arrives here. Only a close that no signer follows is a
  // cancel.
  useEffect(() => {
    if (!closing || signer) return;
    const timer = setTimeout(onClose, 500);
    return () => clearTimeout(timer);
  }, [closing, signer, onClose]);

  if (signer || closing) {
    return (
      <div className="fixed inset-0 z-50 flex items-center justify-center p-4 bg-black/50">
        {signer && (
          <p role="status" className="bg-cloistr-bg-elevated text-cloistr-text rounded-lg p-6">Waiting for your signer…</p>
        )}
      </div>
    );
  }
  return <LoginModal isOpen onClose={() => setClosing(true)} signerUrl={getServiceConfig().signerUrl} />;
}
