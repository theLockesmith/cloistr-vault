import * as ui from '@cloistr/ui';
import toast from 'react-hot-toast';

const SIGN_OUT_TIMEOUT_MS = 5000;

/**
 * Ends this browser's session at the Cloistr signer, and tells the user if the
 * signer does not confirm. Never throws. Clear the page before calling it.
 */
export async function endSignerSession(signerUrl: string): Promise<void> {
  // @cloistr/ui exports its own from 0.52.2, with the same limit and its own
  // notice. Use it as soon as it is there.
  const shared = (ui as { endSignerSession?: (url: string) => Promise<unknown> }).endSignerSession;
  if (shared) {
    await shared(signerUrl);
    return;
  }

  const abort = new AbortController();
  const timer = setTimeout(() => abort.abort(), SIGN_OUT_TIMEOUT_MS);
  try {
    const resp = await fetch(`${signerUrl}/api/v1/users/session/logout`, {
      method: 'POST',
      credentials: 'include',
      keepalive: true,
      signal: abort.signal,
    });
    // 401: there was no signer session to end.
    if (!resp.ok && resp.status !== 401) throw new Error(`signer answered ${resp.status}`);
  } catch (error) {
    console.error('Signer sign-out not confirmed:', error);
    toast.error(
      'You are signed out of Vault, but your Cloistr sign-in did not confirm. Other Cloistr apps in this browser may still be signed in.',
      { duration: 15000 },
    );
  } finally {
    clearTimeout(timer);
  }
}
