import React, { createContext, useContext, useState, useEffect, useLayoutEffect, useRef, ReactNode } from 'react';
import axios from 'axios';
import toast from 'react-hot-toast';
import { withSignerRetry, isRetryableSignerError, isSignedOut, onSignedOutElsewhere, retrySignOut, signedOutAt } from '@cloistr/ui';
import { endSignerSession } from '../services/signerSession';
import { accountName, isOtherAccount, setRequestAccount } from '../services/requestAccount';
import { getServiceConfig } from '@cloistr/collab-common/config';
import { deriveAuthKey, normalizeEmail } from '../crypto/vault';
import { EventSigner, ORIGIN_EVENT_TAG, OTHER_KEY_MESSAGE, withProof } from '../services/reauth';

/** Shown when a request never got an answer, so it is not mistaken for a refusal. */
const UNREACHABLE_MESSAGE = 'Could not reach Vault. Check your connection and try again.';

/**
 * The message for a failed auth request: the server's own words when it
 * answered, UNREACHABLE_MESSAGE when the request never got an answer, and
 * `fallback` otherwise (an error raised before any request was sent).
 */
function authErrorMessage(error: any, fallback: string): string {
  if (error?.response) {
    return error.response.data?.message || error.response.data?.error || fallback;
  }
  if (error?.code === 'ERR_NETWORK' || error?.code === 'ECONNABORTED' || error?.code === 'ETIMEDOUT') {
    return UNREACHABLE_MESSAGE;
  }
  return fallback;
}

/** A team the account owns that other people are in. */
export interface TeamLoss { id: string; name: string; other_members: number; shared_folders: number }
/** A share of one of the account's folders that other people have. */
export interface FolderLoss { id: string; folder_name: string; team_name?: string; other_people: number }
export interface DeletionImpact { teams: TeamLoss[]; shared_folders: FolderLoss[] }
/** The teams and shares the user agreed to remove with their account. */
export interface DeletionAck { acknowledged_teams: string[]; acknowledged_shared_folders: string[] }

interface User {
  id?: string;
  email?: string;
  created_at?: string;
  updated_at?: string;
  auth_method?: string;
  nostr_pubkey?: string;
  pubkey?: string;
  nip05_address?: string;
  lightning_address?: string;
  display_name?: string;
}

interface NIP05LookupResult {
  nip05_address: string;
  pubkey: string;
  relays: string[];
}

interface LightningChallenge {
  k1: string;
  lnurl: string;
  expiresAt: string;
}

interface WebAuthnCredential {
  id: string;
  credential_id: string;
  name: string;
  created_at: string;
  last_used_at?: string;
  backup_eligible: boolean;
  backup_state: boolean;
}

/** How a passkey autofill request ended. */
export type PasskeyAutofillOutcome = 'signed-in' | 'aborted' | 'unsupported' | 'failed';

type SignerProbeOutcome = 'signed-in' | 'none' | 'unreachable';

interface AuthContextType {
  user: User | null;
  token: string | null;
  login: (email: string, password: string) => Promise<void>;
  /** Signs in with a NIP-07 browser extension (window.nostr). */
  /** With the browser's extension, or with a signer the caller has connected. */
  loginWithNostr: (connected?: EventSigner, signal?: AbortSignal) => Promise<void>;
  getLightningChallenge: (lightningAddress: string) => Promise<LightningChallenge>;
  loginWithLightning: (k1: string, signature: string, linkingKey: string) => Promise<void>;
  register: (email: string, password: string, vaultData: string) => Promise<void>;
  registerWithNostr: (publicKey: string, vaultData: string) => Promise<void>;
  verifyNIP05: (nip05Address: string) => Promise<void>;
  lookupNIP05: (nip05Address: string) => Promise<NIP05LookupResult>;
  loginWithWebAuthn: (email: string) => Promise<void>;
  loginWithWebAuthnDiscoverable: () => Promise<void>;
  startPasskeyAutofill: (signal: AbortSignal) => Promise<PasskeyAutofillOutcome>;
  /** `proof` comes from useConfirmIdentity(), as for deleteWebAuthnCredential. */
  registerWebAuthnCredential: (name: string, proof: string) => Promise<WebAuthnCredential>;
  listWebAuthnCredentials: () => Promise<WebAuthnCredential[]>;
  deleteWebAuthnCredential: (credentialId: string, proof: string) => Promise<void>;
  updateWebAuthnCredential: (credentialId: string, name: string) => Promise<void>;
  isWebAuthnAvailable: boolean;
  logout: () => void;
  /** Deletes the signed-in account and everything in it, then signs out here. */
  deleteAccount: (proof: string, ack?: DeletionAck) => Promise<void>;
  /** What other people lose if this account is deleted. */
  accountDeletionImpact: () => Promise<DeletionImpact>;
  loading: boolean;
  sessionMode: 'vault' | 'signer' | null;
  /**
   * Set when the startup signer probe failed due to a transient network error.
   * The session may still be valid — the signer was temporarily unreachable.
   * Never set for a genuine absence of session (HTTP 4xx = no session = null).
   */
  signerProbeError: unknown | null;
  /** Re-runs the signer probe. Call from a recovery screen, not silently. */
  retrySignerProbe: () => Promise<void>;
  /** All keys (hex) of the person the signer session belongs to, once known. */
  signerKeys: string[];
  /**
   * Asks the signer once more whether someone is signed in, and signs them in
   * here if so. For the sign-in page: a signer that does not answer is only
   * reported, not recorded as signerProbeError.
   */
  checkSignerSession: (signal: AbortSignal) => Promise<SignerProbeOutcome>;
  /**
   * Set when the server ended the vault session, as opposed to the user logging
   * out. Holds the page to return to; kept after signing in again so the login
   * route can redirect there, and replaced or cleared by the next sign-out.
   */
  sessionEnded: { returnTo: string; otherAccount?: boolean } | null;
}

const AuthContext = createContext<AuthContextType | undefined>(undefined);

// Configure axios defaults
axios.defaults.baseURL = '/api/v1';
// Send cookies cross-origin so the .cloistr.xyz signer session cookie
// reaches vault.cloistr.xyz automatically on every request.
axios.defaults.withCredentials = true;

/** When Vault saved its session token (ms), to compare with signedOutAt(). */
const TOKEN_SAVED_AT_KEY = 'vault_token_saved_at';

/** When someone last signed out of Vault here on purpose; other tabs follow. */
const SIGNED_OUT_KEY = 'vault_signed_out_at';
const tellOtherTabs = (): void => {
  try {
    localStorage.setItem(SIGNED_OUT_KEY, String(Date.now()));
  } catch {
    // Storage full or blocked: never a reason not to sign out here.
  }
};

/**
 * Build a fetch error with a code that classifySignerError (from @cloistr/ui)
 * recognises as retryable. The signer probe uses HTTP, not NIP-46, but the
 * same retry classification applies: a network exception means "couldn't reach
 * the signer", which is retryable and must not be treated as "no session".
 */
function makeRetryableError(cause: unknown): Error & { code: string } {
  const err = new Error(
    cause instanceof Error ? cause.message : 'Signer unreachable',
  ) as Error & { code: string };
  err.code = 'CONNECTION_FAILED';
  err.cause = cause;
  return err;
}

/** The longest Vault keeps a person on the spinner because the signer is busy. */
const MAX_BUSY_WAIT_MS = 10_000;

/** How long the signer may take over one answer before Vault offers "Try again". */
const SIGNER_ANSWER_LIMIT_MS = 10_000;

/**
 * How long a 429 asks us to wait, in ms: Retry-After in seconds or as a date.
 * 0 when it does not say. Browsers hide the header from other sites unless the
 * signer's answer exposes it, so "does not say" is an ordinary case.
 */
function retryAfterMs(resp: Response): number {
  const value = resp.headers.get('Retry-After')?.trim();
  if (!value) return 0;
  const ms = /^\d+$/.test(value) ? Number(value) * 1000 : Date.parse(value) - Date.now();
  return Number.isFinite(ms) ? Math.max(0, ms) : 0;
}

/**
 * True when an error means the vault session behind `authorization` has ended.
 *
 * The server's session check answers 401 AUTH_INVALID. The /auth/ endpoints use
 * the same code for a wrong password or recovery code, so they never count. The
 * request must also have carried the session in use now: of several 401s at
 * once only the first matches, and a late one cannot end a newer session.
 */
function isSessionEnded(error: any, authorization: unknown): boolean {
  return (
    typeof authorization === 'string' &&
    error?.response?.status === 401 &&
    error.response.data?.code === 'AUTH_INVALID' &&
    !String(error.config?.url ?? '').startsWith('/auth/') &&
    error.config?.headers?.Authorization === authorization
  );
}

/** The current page, or home when it is one only signed-out users see. */
function pageToReturnTo(): string {
  const { pathname, search, hash } = window.location;
  return pathname === '/login' || pathname === '/register' ? '/' : pathname + search + hash;
}

export function AuthProvider({ children }: { children: ReactNode }) {
  const [user, setUser] = useState<User | null>(null);
  const [token, setToken] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [isWebAuthnAvailable, setIsWebAuthnAvailable] = useState(false);
  const [sessionMode, setSessionMode] = useState<'vault' | 'signer' | null>(null);
  /**
   * Tracks a transient signer-probe failure.
   *
   * WHY THIS EXISTS — and why it is NOT a logout signal:
   *
   * session            = who you are (backend JWT + SSO cookie)
   * signer reachability = can we reach signer.cloistr.xyz right now
   *
   * Before this change, a network error during the startup probe cleared the
   * session flag and let ProtectedRoute redirect to /login. That is wrong: the
   * cookie is still valid; only the HTTP request timed out. Users on mobile
   * see this every time they switch apps and back: one hiccup, and they are
   * at a credential prompt for a session that was never actually invalid.
   *
   * signerProbeError is only set for NETWORK errors (fetch throws). An HTTP
   * 401/403 is a genuine "no session" and leaves this null — login IS correct.
   */
  const [signerProbeError, setSignerProbeError] = useState<unknown | null>(null);
  const [signerKeys, setSignerKeys] = useState<string[]>([]);
  // Counts the questions for them, so that a late answer is not kept.
  const signerKeysAsked = useRef(0);
  // They are one person's. The next one in this tab must not sign out as them.
  const forgetSignerKeys = () => {
    signerKeysAsked.current += 1;
    setSignerKeys([]);
  };
  const [sessionEnded, setSessionEnded] = useState<{ returnTo: string; otherAccount?: boolean } | null>(null);

  // Every request names this account. A layout effect, so it is set before any
  // effect below sends one.
  useLayoutEffect(() => setRequestAccount(accountName(user)), [user]);

  useEffect(() => {
    const id = axios.interceptors.response.use(undefined, (error) => {
      const authorization = axios.defaults.headers.common['Authorization'];
      const otherAccount = isOtherAccount(error);
      if (otherAccount || isSessionEnded(error, authorization)) {
        if (otherAccount) setRequestAccount(null); // a second refusal is not news
        // Removed first, synchronously: it is what stops a second 401 matching.
        delete axios.defaults.headers.common['Authorization'];
        // Another tab may have signed in again already; leave its session be.
        if (authorization && `Bearer ${localStorage.getItem('vault_token')}` === authorization) {
          localStorage.removeItem('vault_token');
          localStorage.removeItem(TOKEN_SAVED_AT_KEY);
          localStorage.removeItem('vault_user');
          localStorage.removeItem('vault_session_mode');
        }
        setSessionEnded({ returnTo: pageToReturnTo(), otherAccount });
        setToken(null);
        setUser(null);
        forgetSignerKeys();
        setSessionMode(null);
      }
      return Promise.reject(error);
    });
    return () => axios.interceptors.response.eject(id);
  }, []);

  // Counts the questions to the signer whether someone is signed in. Only the
  // last one may change anything, and a sign-in or sign-out ends that one too:
  // its late answer could put another person beside this one's token.
  const signerQuestion = useRef(0);
  const endSignerQuestion = () => {
    signerQuestion.current += 1;
  };

  // Signed in some other way: an unreachable signer no longer matters, and must
  // neither cover the vault nor be asked again. A layout effect, so that the
  // error screen does not show first.
  useLayoutEffect(() => {
    endSignerQuestion();
    if (user) setSignerProbeError(null);
  }, [user]);

  // Keep probe-error state in a ref so the visibilitychange handler always
  // reads the current value without being torn down and re-registered on every
  // state change (the same pattern useRelayReconnect uses for authState).
  const signerProbeErrorRef = useRef<unknown | null>(null);
  useEffect(() => {
    signerProbeErrorRef.current = signerProbeError;
  }, [signerProbeError]);

  useEffect(() => {
    // Check WebAuthn availability
    setIsWebAuthnAvailable(
      typeof window !== 'undefined' &&
      window.PublicKeyCredential !== undefined &&
      typeof window.PublicKeyCredential === 'function'
    );

    void (async () => {
      // 1. Vault token takes precedence -- restore immediately.
      const storedToken = localStorage.getItem('vault_token');
      const storedUser = localStorage.getItem('vault_user');

      // A sign-out in another Cloistr app since this session was saved ends
      // it here too, even though Vault was closed at the time. A session
      // saved by an older build has no time: it counts as saved now, once.
      if (storedToken && !localStorage.getItem(TOKEN_SAVED_AT_KEY)) {
        localStorage.setItem(TOKEN_SAVED_AT_KEY, String(Date.now()));
      }
      if (storedToken && signedOutAt() > Number(localStorage.getItem(TOKEN_SAVED_AT_KEY))) {
        localStorage.removeItem('vault_token');
        localStorage.removeItem('vault_user');
        localStorage.removeItem('vault_session_mode');
        localStorage.removeItem(TOKEN_SAVED_AT_KEY);
        // End it on the server too, so the dropped token stops working there.
        void axios
          .post('/auth/logout', undefined, { headers: { Authorization: `Bearer ${storedToken}` } })
          .catch(() => {});
      } else if (storedToken && storedUser) {
        try {
          setToken(storedToken);
          setUser(JSON.parse(storedUser));
          axios.defaults.headers.common['Authorization'] = `Bearer ${storedToken}`;
          setSessionMode('vault');
          setLoading(false);
          return;
        } catch (error) {
          console.error('Error parsing stored user data:', error);
          localStorage.removeItem('vault_token');
          localStorage.removeItem(TOKEN_SAVED_AT_KEY);
          localStorage.removeItem('vault_user');
        }
      }

      // 2. No vault token -- probe the signer for a shared session.
      //    The .cloistr.xyz auth_token cookie rides automatically because
      //    withCredentials = true is set globally above.
      //    Keep loading=true through all retry attempts. ProtectedRoute should
      //    show the spinner, not the recovery screen, while retries are in
      //    flight. Only after doSignerProbe() finishes (success, no-session,
      //    or retries-exhausted) does the loading state resolve.
      await doSignerProbe();
      setLoading(false);
    })();
  }, []);

  /**
   * Part 4 — reconnect on visibilitychange.
   *
   * When the OS backgrounds the page (app-switcher, file picker, screen lock)
   * it can kill HTTP connections in flight. If that happened to the startup
   * probe, signerProbeError is set and the recovery screen is showing. When the
   * user flips back to the tab, re-run the probe silently so a mere background
   * trip does not keep them on the recovery screen indefinitely.
   *
   * Registered once; the handler reads current state via refs so it never needs
   * to be torn down and re-added on state changes (avoids the listen-gap during
   * rapid transitions that useRelayReconnect also avoids with the same pattern).
   */
  useEffect(() => {
    const DEBOUNCE_MS = 300;
    let timer: ReturnType<typeof setTimeout> | null = null;

    const scheduleReprobe = () => {
      if (timer !== null) clearTimeout(timer);
      timer = setTimeout(() => {
        timer = null;
        // Only re-probe when a transient failure is on record. If the user is
        // already signed in (sessionMode set) or at the deliberate login page
        // (no error, no session), there is nothing to recover.
        if (signerProbeErrorRef.current !== null) {
          void doSignerProbe();
        }
      }, DEBOUNCE_MS);
    };

    const onVisibilityChange = () => {
      if (document.visibilityState === 'visible') {
        scheduleReprobe();
      }
    };

    const onOnline = () => {
      scheduleReprobe();
    };

    document.addEventListener('visibilitychange', onVisibilityChange);
    window.addEventListener('online', onOnline);

    return () => {
      document.removeEventListener('visibilitychange', onVisibilityChange);
      window.removeEventListener('online', onOnline);
      if (timer !== null) clearTimeout(timer);
    };
  }, []); // empty deps: handler reads current state via ref

  // When this page's session began: a sign-out stamped after it ends it.
  // A Vault token counts from when it was saved (the stored time, if the
  // stored token is this one), a signer session from when the probe found it.
  const tokenSinceRef = useRef(0);
  const signerSinceRef = useRef(0);
  useEffect(() => {
    if (!token) tokenSinceRef.current = 0;
    else if (localStorage.getItem('vault_token') === token) tokenSinceRef.current = Number(localStorage.getItem(TOKEN_SAVED_AT_KEY) ?? 0);
    else tokenSinceRef.current = Date.now();
  }, [token]);

  /**
   * Signed out in another Cloistr app while this tab is open: sign out here
   * too, so VaultContext locks the vault and wipes its key. The signer is not
   * asked again; the app that signed out did that.
   */
  useEffect(() => {
    if (!user) return;
    const since = sessionMode === 'signer' ? signerSinceRef.current : tokenSinceRef.current;
    const signOutHere = () => {
      const endedToken = token;
      setToken(null);
      setUser(null);
      forgetSignerKeys();
      setSessionMode(null);
      setSignerProbeError(null);
      if (!endedToken || localStorage.getItem('vault_token') === endedToken) {
        localStorage.removeItem('vault_token');
        localStorage.removeItem(TOKEN_SAVED_AT_KEY);
        localStorage.removeItem('vault_user');
        localStorage.removeItem('vault_session_mode');
      }
      delete axios.defaults.headers.common['Authorization'];
      // End the token on the server too, so it stops working there.
      if (endedToken) {
        void axios
          .post('/auth/logout', undefined, { headers: { Authorization: `Bearer ${endedToken}` } })
          .catch(() => {});
      }
    };
    const stop = onSignedOutElsewhere(() => since, signOutHere);
    // Signed out of Vault in another tab. An email account leaves no shared
    // mark, because it has no Cloistr session to end.
    const onStorage = (e: StorageEvent) => {
      if (e.key === SIGNED_OUT_KEY && e.newValue) signOutHere();
    };
    window.addEventListener('storage', onStorage);
    return () => {
      stop();
      window.removeEventListener('storage', onStorage);
    };
  }, [user, sessionMode, token]);

  /**
   * Probe signer.cloistr.xyz for a shared session using withSignerRetry.
   *
   * THREE OUTCOMES:
   *  - success:    session found, setUser + setSessionMode('signer')
   *  - no-session: HTTP 4xx other than 429, fall through — user stays null, login is correct
   *  - retryable exhausted: network error, 429 or 5xx after 3 attempts, setSignerProbeError
   *
   * This function is exported as retrySignerProbe so the recovery screen can
   * call it when the user clicks "Try again".
   *
   * With a signal it runs for the sign-in page (checkSignerSession): once
   * aborted it changes nothing, and a failure is returned, not recorded.
   */
  const doSignerProbe = async (signal?: AbortSignal): Promise<SignerProbeOutcome> => {
    endSignerQuestion();
    const question = signerQuestion.current;
    const askedAt = Date.now();
    const over = () => signal?.aborted || question !== signerQuestion.current;
    setSignerProbeError(null);
    // A sign-out in this browser that the signer never confirmed (it did not
    // answer) leaves the shared marker. Its session may still be alive: finish
    // the sign-out first and restore nothing, also if the signer fails again.
    // Otherwise the person is signed back in without a password.
    // Read it the way @cloistr/ui does: without its runtime config it throws,
    // and that is not a sign-out.
    let unconfirmedSignOut = false;
    try {
      unconfirmedSignOut = isSignedOut();
    } catch {
      unconfirmedSignOut = false;
    }
    if (unconfirmedSignOut) {
      // Not endSignerSession: that is a new sign-out, and would also end a
      // sign-in made since with an extension or a signer link in another app.
      await retrySignOut(getServiceConfig().signerUrl);
      localStorage.removeItem('vault_session_mode');
      return 'none';
    }
    // Set by a 429: the earliest time the signer wants to be asked again.
    let notBefore = 0;
    // Set when that is too far off to wait for, or the signer took a request and
    // never answered it: stop asking, show "Try again".
    let stopAsking = false;
    try {
      const signerUser = await withSignerRetry<User | null>(
        async () => {
          const wait = notBefore - Date.now();
          if (wait > 0) await new Promise((resolve) => setTimeout(resolve, wait));
          const signerUrl = getServiceConfig().signerUrl;
          const answer = async (path: string, signal: AbortSignal): Promise<{ ok: boolean; body: any }> => {
            let resp: Response;
            try {
              resp = await fetch(`${signerUrl}${path}`, { credentials: 'include', signal });
            } catch (fetchErr) {
              // Network-level failure: socket closed, DNS failed, offline.
              // Promote to a retryable error so withSignerRetry will back off
              // and try again before giving up.
              throw makeRetryableError(fetchErr);
            }
            // A 429 is a busy signer, and says nothing about the session
            // either. Wait as long as it asks before the next attempt.
            if (resp.status === 429) {
              const wait = retryAfterMs(resp);
              notBefore = Date.now() + wait;
              if (wait > MAX_BUSY_WAIT_MS) {
                stopAsking = true;
                // No retryable code: withSignerRetry must stop here.
                throw new Error('signer answered 429');
              }
            }
            // A 5xx is the signer failing, not a decision that there is no
            // session: retry, then end on "Try again", never on sign-in.
            if (resp.status === 429 || resp.status >= 500) {
              throw makeRetryableError(new Error(`signer answered ${resp.status}`));
            }
            return { ok: resp.ok, body: resp.ok ? await resp.json().catch(() => null) : null };
          };
          // The limit covers the body too: a signer can hang halfway.
          const ask = async (path: string): Promise<{ ok: boolean; body: any }> => {
            const abort = new AbortController();
            let timer: ReturnType<typeof setTimeout> | undefined;
            const limit = new Promise<never>((_, reject) => {
              timer = setTimeout(() => {
                stopAsking = true;
                // No retryable code: the person has waited long enough.
                reject(new Error('signer did not answer in time'));
                abort.abort();
              }, SIGNER_ANSWER_LIMIT_MS);
            });
            try {
              return await Promise.race([answer(path, abort.signal), limit]);
            } finally {
              clearTimeout(timer);
            }
          };

          // VAULT-03: /api/v1/session answers 200 whether or not anyone is
          // signed in, so a signed-out page makes no failing request. Only
          // with a session does Vault ask users/me for the name and address.
          // A signer without the route answers 4xx: ask users/me as before.
          const state = await ask('/api/v1/session');
          if (state.body?.authenticated === false) return null;

          const resp = await ask('/api/v1/users/me');
          if (resp.ok) {
            const data = resp.body;
            if (data?.pubkey) {
              return {
                pubkey: data.pubkey,
                nostr_pubkey: data.pubkey,
                // A signer session is a Nostr identity.
                auth_method: 'nostr',
                display_name: data.display_name ?? data.name ?? undefined,
                nip05_address: data.nip05 ?? undefined,
              } as User;
            }
          }
          // Any other 4xx: the signer reached a decision that there is no
          // valid session. This is NOT retryable (429 and 5xx were above).
          // Return null to signal "no session, fall through to login".
          return null;
        },
        { attempts: 3, baseDelayMs: 300, maxDelayMs: 4000 },
      );

      // Signed out in another app or tab since: the answer is from before that.
      if (over() || signedOutAt() > askedAt) return 'none';
      if (signerUser !== null) {
        signerSinceRef.current = Date.now();
        setUser(signerUser);
        setSessionMode('signer');
        localStorage.setItem('vault_session_mode', 'signer');
        void loadSignerKeys();
        return 'signed-in';
      } else {
        // Genuine no-session from the server. Clearing this flag is correct:
        // the user is not signed in via the signer.
        localStorage.removeItem('vault_session_mode');
        // signerProbeError stays null — the user should see the login page.
        return 'none';
      }
    } catch (err) {
      console.debug('Signer probe failed:', err);
      if (signal) return 'unreachable';
      if (over()) return 'none';
      // withSignerRetry rethrows after all attempts are exhausted.
      // The error carries code='CONNECTION_FAILED', so isRetryableSignerError
      // is true — this was a transient failure, NOT a session invalidation.
      if (stopAsking || isRetryableSignerError(err)) {
        // Keep vault_session_mode if it was set: we believe the user still has
        // a valid signer session, we just couldn't reach it. Clearing the flag
        // here would send them to the login page — exactly the bug we are fixing.
        setSignerProbeError(stopAsking ? makeRetryableError(err) : err);
      } else {
        // Unexpected terminal error during the probe. Treat as no-session.
        localStorage.removeItem('vault_session_mode');
      }
      return 'unreachable';
    }
  };

  // For signing out: says which sessions are this person's own. Not needed to
  // work, so nothing waits for it and a failure leaves only the key shown.
  const loadSignerKeys = async (): Promise<void> => {
    forgetSignerKeys();
    const asked = signerKeysAsked.current;
    try {
      const resp = await fetch(`${getServiceConfig().signerUrl}/api/v1/keys`, { credentials: 'include' });
      if (!resp.ok) return;
      const body = await resp.json();
      const keys: any[] = Array.isArray(body) ? body : body?.keys ?? [];
      if (asked !== signerKeysAsked.current) return;
      setSignerKeys(keys.map((k) => k?.pubkey).filter((k) => typeof k === 'string'));
    } catch {
      // as above
    }
  };

  const retrySignerProbe = async (): Promise<void> => {
    await doSignerProbe();
  };

  const login = async (email: string, password: string) => {
    endSignerQuestion();
    try {
      setLoading(true);
      // The master password decrypts the vault, so it never goes to the
      // server. Sign in with a key derived from it instead.
      // The server stores and finds accounts under the same normalised email
      // the auth key is salted with.
      email = normalizeEmail(email);
      const authKey = await deriveAuthKey(email, password);
      let response;
      try {
        response = await axios.post('/auth/login', { method: 'email', email, auth_key: authKey });
      } catch (error: any) {
        if (error.response?.status !== 409 || error.response?.data?.code !== 'AUTH_UPGRADE_REQUIRED') {
          throw error;
        }
        // An account created before auth keys existed: the server can only
        // check the password. Send it this once, with the auth key to store
        // in its place; the server will not accept the password again.
        response = await axios.post('/auth/login', { method: 'email', email, password, auth_key: authKey });
      }

      const { token: newToken, user: newUser } = response.data;

      setToken(newToken);
      setUser(newUser);

      localStorage.setItem('vault_token', newToken);
      localStorage.setItem(TOKEN_SAVED_AT_KEY, String(Date.now()));
      localStorage.setItem('vault_user', JSON.stringify(newUser));

      axios.defaults.headers.common['Authorization'] = `Bearer ${newToken}`;

      toast.success('Successfully logged in!');
    } catch (error: any) {
      const message = authErrorMessage(error, 'Login failed');
      toast.error(message);
      throw error;
    } finally {
      setLoading(false);
    }
  };

  const loginWithNostr = async (connected?: EventSigner, signal?: AbortSignal) => {
    endSignerQuestion();
    try {
      // The spinner replaces the sign-in page, and with it the caller that
      // holds a connected signer; that caller shows its own wait.
      if (!connected) setLoading(true);
      const nostr = connected ?? (window as any).nostr;
      if (!nostr?.getPublicKey || !nostr?.signEvent) {
        throw new Error('No Nostr browser extension found. Install one (for example nos2x or Alby), or sign in through the Cloistr signer.');
      }
      // NIP-42-style proof: sign a kind 22242 event carrying a one-time
      // challenge from the server and naming this site, which is what tells it
      // apart from a relay login. The key never leaves the extension.
      const pubkey: string = await nostr.getPublicKey();
      const { data } = await axios.post('/auth/nostr/challenge', { public_key: pubkey });
      const signed = await nostr.signEvent({
        kind: 22242,
        ...(connected && { pubkey }),
        created_at: Math.floor(Date.now() / 1000),
        tags: [['challenge', data.challenge], [ORIGIN_EVENT_TAG, window.location.origin]],
        content: '',
      });
      // The account can be switched in the extension while it asks.
      if (signed?.pubkey && signed.pubkey !== pubkey) throw new Error(OTHER_KEY_MESSAGE);
      if (signal?.aborted) throw new Error('cancelled');
      const response = await axios.post('/auth/login', {
        method: 'nostr',
        nostr_pubkey: pubkey,
        signed_event: JSON.stringify(signed),
      });
      if (signal?.aborted) throw new Error('cancelled');

      const { token: newToken, user: newUser } = response.data;

      setToken(newToken);
      setUser(newUser);

      localStorage.setItem('vault_token', newToken);
      localStorage.setItem(TOKEN_SAVED_AT_KEY, String(Date.now()));
      localStorage.setItem('vault_user', JSON.stringify(newUser));

      axios.defaults.headers.common['Authorization'] = `Bearer ${newToken}`;

      toast.success('Successfully logged in with Nostr!');
    } catch (error: any) {
      const message = error.response?.data?.message || error.response?.data?.error || error.message || 'Nostr login failed';
      if (!signal?.aborted) toast.error(message);
      throw error;
    } finally {
      setLoading(false);
    }
  };

  const getLightningChallenge = async (lightningAddress: string): Promise<LightningChallenge> => {
    try {
      setLoading(true);
      const response = await axios.post('/auth/lightning/challenge', {
        lightning_address: lightningAddress,
      });

      return {
        k1: response.data.k1,
        lnurl: response.data.lnurl,
        expiresAt: response.data.expires_at,
      };
    } catch (error: any) {
      const message = error.response?.data?.message || 'Failed to get Lightning challenge';
      toast.error(message);
      throw error;
    } finally {
      setLoading(false);
    }
  };

  const loginWithLightning = async (k1: string, signature: string, linkingKey: string) => {
    endSignerQuestion();
    try {
      setLoading(true);
      const response = await axios.post('/auth/login', {
        method: 'lightning_address',
        k1,
        signature,
        linking_key: linkingKey,
      });

      const { token: newToken, user: newUser } = response.data;

      setToken(newToken);
      setUser(newUser);

      localStorage.setItem('vault_token', newToken);
      localStorage.setItem(TOKEN_SAVED_AT_KEY, String(Date.now()));
      localStorage.setItem('vault_user', JSON.stringify(newUser));

      axios.defaults.headers.common['Authorization'] = `Bearer ${newToken}`;

      toast.success('Successfully logged in with Lightning!');
    } catch (error: any) {
      const message = error.response?.data?.message || 'Lightning login failed';
      toast.error(message);
      throw error;
    } finally {
      setLoading(false);
    }
  };

  const register = async (email: string, password: string, vaultData: string) => {
    try {
      setLoading(true);
      await axios.post('/auth/register', {
        method: 'email',
        email: normalizeEmail(email),
        auth_key: await deriveAuthKey(email, password),
        vault_data: vaultData,
      });

      toast.success('Account created successfully! Please log in.');
    } catch (error: any) {
      const message = authErrorMessage(error, 'Registration failed');
      toast.error(message);
      throw error;
    } finally {
      setLoading(false);
    }
  };

  const registerWithNostr = async (publicKey: string, vaultData: string) => {
    try {
      setLoading(true);
      await axios.post('/auth/register', {
        method: 'nostr',
        nostr_pubkey: publicKey,
        vault_data: vaultData,
      });

      toast.success('Account created successfully with Nostr! Please log in.');
    } catch (error: any) {
      const message = error.response?.data?.message || 'Nostr registration failed';
      toast.error(message);
      throw error;
    } finally {
      setLoading(false);
    }
  };

  // verifyNIP05, lookupNIP05 and registerWebAuthnCredential run from the
  // signed-in Settings page and must not set `loading`: ProtectedRoute swaps
  // the page for a spinner while it is true, unmounting Settings mid-call so
  // the result is dropped. Settings keeps its own busy state.
  const verifyNIP05 = async (nip05Address: string) => {
    try {
      await axios.post('/nip05/verify', {
        nip05_address: nip05Address,
      });

      // Update local user state with verified NIP-05
      if (user) {
        const updatedUser = { ...user, nip05_address: nip05Address };
        setUser(updatedUser);
        localStorage.setItem('vault_user', JSON.stringify(updatedUser));
      }

      toast.success('NIP-05 address verified successfully!');
    } catch (error: any) {
      const message = error.response?.data?.message || 'NIP-05 verification failed';
      toast.error(message);
      throw error;
    }
  };

  const lookupNIP05 = async (nip05Address: string): Promise<NIP05LookupResult> => {
    try {
      const response = await axios.get(`/nip05/lookup?address=${encodeURIComponent(nip05Address)}`);
      return response.data;
    } catch (error: any) {
      const message = error.response?.data?.message || 'NIP-05 lookup failed';
      toast.error(message);
      throw error;
    }
  };

  // WebAuthn helper functions
  const arrayBufferToBase64Url = (buffer: ArrayBuffer): string => {
    const bytes = new Uint8Array(buffer);
    let binary = '';
    bytes.forEach((b) => binary += String.fromCharCode(b));
    return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=/g, '');
  };

  const base64UrlToArrayBuffer = (base64url: string): ArrayBuffer => {
    const base64 = base64url.replace(/-/g, '+').replace(/_/g, '/');
    const padding = '='.repeat((4 - base64.length % 4) % 4);
    const binary = atob(base64 + padding);
    const bytes = new Uint8Array(binary.length);
    for (let i = 0; i < binary.length; i++) {
      bytes[i] = binary.charCodeAt(i);
    }
    return bytes.buffer;
  };

  const loginWithWebAuthn = async (email: string) => {
    if (!isWebAuthnAvailable) {
      throw new Error('WebAuthn is not supported in this browser');
    }

    endSignerQuestion();
    try {
      setLoading(true);

      // Step 1: Get challenge from server
      const beginResponse = await axios.post('/auth/webauthn/login/begin', { email });
      const options = beginResponse.data;

      // Convert base64url strings to ArrayBuffers
      options.publicKey.challenge = base64UrlToArrayBuffer(options.publicKey.challenge);
      if (options.publicKey.allowCredentials) {
        options.publicKey.allowCredentials = options.publicKey.allowCredentials.map((cred: any) => ({
          ...cred,
          id: base64UrlToArrayBuffer(cred.id),
        }));
      }

      // Step 2: Get credential from authenticator
      const credential = await navigator.credentials.get({
        publicKey: options.publicKey,
      }) as PublicKeyCredential;

      if (!credential) {
        throw new Error('No credential returned');
      }

      const response = credential.response as AuthenticatorAssertionResponse;

      // Step 3: Send credential to server
      const finishResponse = await axios.post('/auth/webauthn/login/finish', {
        email,
        id: credential.id,
        rawId: arrayBufferToBase64Url(credential.rawId),
        type: credential.type,
        response: {
          authenticatorData: arrayBufferToBase64Url(response.authenticatorData),
          clientDataJSON: arrayBufferToBase64Url(response.clientDataJSON),
          signature: arrayBufferToBase64Url(response.signature),
          userHandle: response.userHandle ? arrayBufferToBase64Url(response.userHandle) : null,
        },
      });

      const { token: newToken, user: newUser } = finishResponse.data;

      setToken(newToken);
      setUser(newUser);

      localStorage.setItem('vault_token', newToken);
      localStorage.setItem(TOKEN_SAVED_AT_KEY, String(Date.now()));
      localStorage.setItem('vault_user', JSON.stringify(newUser));

      axios.defaults.headers.common['Authorization'] = `Bearer ${newToken}`;

      toast.success('Successfully logged in with passkey!');
    } catch (error: any) {
      // The server does not say whether an address has a passkey, so this is
      // also what somebody without one gets: name the other ways in.
      const message = error?.name === 'NotAllowedError'
        ? 'No passkey was used. If you have none for this email address, sign in another way.'
        : error.response?.data?.message || error.message || 'Passkey login failed';
      toast.error(message);
      throw error;
    } finally {
      setLoading(false);
    }
  };

  /** Sends a discoverable-login assertion to the server and stores the session. */
  const finishDiscoverableLogin = async (sessionId: string, credential: PublicKeyCredential) => {
    const response = credential.response as AuthenticatorAssertionResponse;
    const finishResponse = await axios.post('/auth/webauthn/login/finish', {
      session_id: sessionId,
      id: credential.id,
      rawId: arrayBufferToBase64Url(credential.rawId),
      type: credential.type,
      response: {
        authenticatorData: arrayBufferToBase64Url(response.authenticatorData),
        clientDataJSON: arrayBufferToBase64Url(response.clientDataJSON),
        signature: arrayBufferToBase64Url(response.signature),
        userHandle: response.userHandle ? arrayBufferToBase64Url(response.userHandle) : null,
      },
    });

    const { token: newToken, user: newUser } = finishResponse.data;

    setToken(newToken);
    setUser(newUser);

    localStorage.setItem('vault_token', newToken);
    localStorage.setItem(TOKEN_SAVED_AT_KEY, String(Date.now()));
    localStorage.setItem('vault_user', JSON.stringify(newUser));

    axios.defaults.headers.common['Authorization'] = `Bearer ${newToken}`;

    toast.success('Successfully logged in with passkey!');
  };

  const beginDiscoverableLogin = async (signal?: AbortSignal) => {
    const beginResponse = await axios.post(
      '/auth/webauthn/login/begin/discoverable',
      undefined,
      signal ? { signal } : undefined,
    );
    const { options, session_id } = beginResponse.data;
    options.publicKey.challenge = base64UrlToArrayBuffer(options.publicKey.challenge);
    return { publicKey: options.publicKey, sessionId: session_id as string };
  };

  const loginWithWebAuthnDiscoverable = async () => {
    if (!isWebAuthnAvailable) {
      throw new Error('WebAuthn is not supported in this browser');
    }

    endSignerQuestion();
    try {
      setLoading(true);

      // Step 1: Get challenge from server (no email needed)
      const { publicKey, sessionId } = await beginDiscoverableLogin();

      // Step 2: Get credential from authenticator (browser will show available passkeys)
      const credential = await navigator.credentials.get({
        publicKey,
        mediation: 'optional',
      }) as PublicKeyCredential;

      if (!credential) {
        throw new Error('No credential returned');
      }

      // Step 3: Send credential to server
      await finishDiscoverableLogin(sessionId, credential);
    } catch (error: any) {
      const message = error.response?.data?.message || error.message || 'Passkey login failed';
      toast.error(message);
      throw error;
    } finally {
      setLoading(false);
    }
  };

  /**
   * Passkey autofill: holds a conditional WebAuthn request open so the browser
   * lists saved passkeys in the autofill of any field marked
   * `autocomplete="username webauthn"`. It can wait for minutes, so it leaves
   * `loading` alone until the user actually picks a passkey, and treats being
   * cancelled through `signal` as normal. Resolves with what happened instead
   * of throwing; the login page uses that to decide whether to re-arm.
   */
  const startPasskeyAutofill = async (signal: AbortSignal): Promise<PasskeyAutofillOutcome> => {
    const PKC: any = typeof window !== 'undefined' ? window.PublicKeyCredential : undefined;
    if (!isWebAuthnAvailable || typeof PKC?.isConditionalMediationAvailable !== 'function') {
      return 'unsupported';
    }
    let picked = false;
    try {
      if (!(await PKC.isConditionalMediationAvailable())) return 'unsupported';
      if (signal.aborted) return 'aborted';

      const { publicKey, sessionId } = await beginDiscoverableLogin(signal);
      if (signal.aborted) return 'aborted';

      const credential = await navigator.credentials.get({
        publicKey,
        mediation: 'conditional',
        signal,
      } as CredentialRequestOptions) as PublicKeyCredential | null;
      if (!credential) return 'aborted';
      picked = true;

      endSignerQuestion();
      setLoading(true);
      try {
        await finishDiscoverableLogin(sessionId, credential);
      } finally {
        setLoading(false);
      }
      return 'signed-in';
    } catch (error: any) {
      if (signal.aborted || error?.name === 'AbortError' || axios.isCancel(error)) return 'aborted';
      // Before the user picks a passkey, a failure (say, the rate limit on
      // the challenge request) is not theirs to hear about; after, it is.
      if (picked) {
        toast.error(error?.response?.data?.message || error?.message || 'Passkey login failed');
      }
      return 'failed';
    }
  };

  const registerWebAuthnCredential = async (name: string, proof: string): Promise<WebAuthnCredential> => {
    if (!isWebAuthnAvailable) {
      throw new Error('WebAuthn is not supported in this browser');
    }

    try {
      // Step 1: Get registration options from server
      const beginResponse = await axios.post('/user/webauthn/register/begin', undefined, withProof(proof));
      const options = beginResponse.data;

      // Convert base64url strings to ArrayBuffers
      options.publicKey.challenge = base64UrlToArrayBuffer(options.publicKey.challenge);
      options.publicKey.user.id = base64UrlToArrayBuffer(options.publicKey.user.id);
      if (options.publicKey.excludeCredentials) {
        options.publicKey.excludeCredentials = options.publicKey.excludeCredentials.map((cred: any) => ({
          ...cred,
          id: base64UrlToArrayBuffer(cred.id),
        }));
      }

      // Ask for the PRF extension so this credential can unlock the vault, not
      // just prove identity. The server requests it too; setting it here as
      // well means a client talking to an older replica mid-rollout still gets
      // a PRF-capable passkey. PRF must be requested at creation — an
      // authenticator will not retrofit hmac-secret onto an existing
      // credential.
      options.publicKey.extensions = {
        ...(options.publicKey.extensions || {}),
        prf: {},
      };

      // Step 2: Create credential with authenticator
      const credential = await navigator.credentials.create({
        publicKey: options.publicKey,
      }) as PublicKeyCredential;

      if (!credential) {
        throw new Error('No credential returned');
      }

      const response = credential.response as AuthenticatorAttestationResponse;
      // `enabled` reports whether the authenticator will evaluate the PRF for
      // this credential. Absent or false means the passkey signs in fine but
      // can never unlock the vault, which is worth saying at registration
      // rather than letting the user discover it at the lock screen.
      const prfEnabled =
        (credential.getClientExtensionResults() as { prf?: { enabled?: boolean } }).prf?.enabled ===
        true;

      // Step 3: Send credential to server
      const finishResponse = await axios.post(`/user/webauthn/register/finish?name=${encodeURIComponent(name)}`, {
        id: credential.id,
        rawId: arrayBufferToBase64Url(credential.rawId),
        type: credential.type,
        response: {
          attestationObject: arrayBufferToBase64Url(response.attestationObject),
          clientDataJSON: arrayBufferToBase64Url(response.clientDataJSON),
        },
      }, withProof(proof));

      if (prfEnabled) {
        toast.success('Passkey registered — you can enable vault unlock for it in Settings');
      } else {
        toast.success('Passkey registered successfully!');
        toast('This passkey can sign you in but cannot unlock your vault', { icon: 'ℹ️' });
      }
      return finishResponse.data.credential;
    } catch (error: any) {
      const message = error.response?.data?.message || error.message || 'Failed to register passkey';
      toast.error(message);
      throw error;
    }
  };

  const listWebAuthnCredentials = async (): Promise<WebAuthnCredential[]> => {
    try {
      const response = await axios.get('/user/webauthn/credentials');
      return response.data.credentials || [];
    } catch (error: any) {
      const message = error.response?.data?.message || 'Failed to list passkeys';
      toast.error(message);
      throw error;
    }
  };

  const deleteWebAuthnCredential = async (credentialId: string, proof: string) => {
    try {
      await axios.delete(`/user/webauthn/credentials/${encodeURIComponent(credentialId)}`, withProof(proof));
      toast.success('Passkey removed successfully');
    } catch (error: any) {
      const message = error.response?.data?.message || 'Failed to remove passkey';
      toast.error(message);
      throw error;
    }
  };

  const updateWebAuthnCredential = async (credentialId: string, name: string) => {
    try {
      await axios.put(`/user/webauthn/credentials/${encodeURIComponent(credentialId)}`, { name });
      toast.success('Passkey renamed successfully');
    } catch (error: any) {
      const message = error.response?.data?.message || 'Failed to rename passkey';
      toast.error(message);
      throw error;
    }
  };

  const accountDeletionImpact = async (): Promise<DeletionImpact> => (await axios.get('/account/deletion-impact')).data;

  const deleteAccount = async (proof: string, ack?: DeletionAck) => {
    try {
      await axios.delete('/account', { ...withProof(proof), data: ack ?? {} });
    } catch (error: any) {
      toast.error(error.response?.data?.message || 'Could not delete the account');
      throw error;
    }
    tellOtherTabs();
    setSessionEnded(null);
    setToken(null);
    setUser(null);
    forgetSignerKeys();
    setSessionMode(null);
    setSignerProbeError(null);
    localStorage.removeItem('vault_token');
    localStorage.removeItem(TOKEN_SAVED_AT_KEY);
    localStorage.removeItem('vault_user');
    localStorage.removeItem('vault_session_mode');
    delete axios.defaults.headers.common['Authorization'];
    toast.success('Your account has been deleted');
  };

  const logout = async () => {
    const endedToken = token;

    // Clear this page before telling any server: VaultContext locks the vault
    // when the session goes, and that must not wait on the network.
    // In signer mode the .cloistr.xyz cookie stays valid; vault just forgets it.
    tellOtherTabs();
    setSessionEnded(null);
    setToken(null);
    setUser(null);
    forgetSignerKeys();
    setSessionMode(null);
    setSignerProbeError(null);
    localStorage.removeItem('vault_token');
    localStorage.removeItem(TOKEN_SAVED_AT_KEY);
    localStorage.removeItem('vault_user');
    localStorage.removeItem('vault_session_mode');
    delete axios.defaults.headers.common['Authorization'];
    toast.success('Logged out successfully');

    if (!endedToken) return;
    try {
      await axios.post('/auth/logout', undefined, { headers: { Authorization: `Bearer ${endedToken}` } });
    } catch (error) {
      console.error('Logout error:', error);
    }
  };

  const value = {
    user,
    token,
    login,
    loginWithNostr,
    getLightningChallenge,
    loginWithLightning,
    register,
    registerWithNostr,
    verifyNIP05,
    lookupNIP05,
    loginWithWebAuthn,
    loginWithWebAuthnDiscoverable,
    startPasskeyAutofill,
    registerWebAuthnCredential,
    listWebAuthnCredentials,
    deleteWebAuthnCredential,
    updateWebAuthnCredential,
    isWebAuthnAvailable,
    logout,
    deleteAccount,
    accountDeletionImpact,
    loading,
    sessionMode,
    signerProbeError,
    retrySignerProbe,
    signerKeys,
    checkSignerSession: doSignerProbe,
    sessionEnded,
  };

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth() {
  const context = useContext(AuthContext);
  if (context === undefined) {
    throw new Error('useAuth must be used within an AuthProvider');
  }
  return context;
}
