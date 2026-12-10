import React, { createContext, useContext, useState, useEffect, useLayoutEffect, useCallback, useRef, ReactNode } from 'react';
import { useAuth } from './AuthContext';
import * as vaultCrypto from '../crypto/vault';
import type { UnlockedVault } from '../crypto/vault';
import { PrfCancelledError, PrfUnsupportedError, evaluatePrf, evaluatePrfForCredential } from '../crypto/prf';
import axios from 'axios';
import toast from 'react-hot-toast';

export interface VaultAttachment {
  /** Original filename. */
  name: string;
  /** MIME type, e.g. "image/png". */
  mime: string;
  /** Base64-encoded file content. Stored encrypted inside the vault blob. */
  data: string;
}

export interface VaultEntry {
  id: string;
  type: 'login' | 'note' | 'card' | 'identity' | 'totp';
  name: string;
  fields: Record<string, string>;
  notes: string;
  created_at: string;
  updated_at: string;
  favorite: boolean;
  folder_id?: string;
  /** Arbitrary user-defined fields (label → value). */
  custom_fields?: Array<{ label: string; value: string }>;
  /** Small attachments stored as base64 inside the encrypted blob. */
  attachments?: VaultAttachment[];
}

export interface VaultFolder {
  id: string;
  name: string;
  created_at: string;
}

export interface VaultData {
  entries: VaultEntry[];
  folders: VaultFolder[];
}

/** An item the user was still typing, not yet saved. */
export interface EntryDraft {
  mode: 'add' | 'edit';
  entry: VaultEntry;
}

interface VaultContextType {
  isLocked: boolean;
  vaultData: VaultData | null;
  loading: boolean;
  saving: boolean;
  unlock: (masterPassword: string) => Promise<boolean>;
  /** Unlocks using an enrolled passkey via the WebAuthn PRF extension. */
  unlockWithPasskey: () => Promise<boolean>;
  /** True when this vault has at least one passkey enrolled for unlock. */
  passkeyUnlockAvailable: boolean;
  /** Enrols a passkey as an additional unlock factor. Requires an open vault. */
  enrollPasskeyUnlock: (credentialId: string, label?: string) => Promise<void>;
  /** Removes a passkey unlock factor. The master password always remains. */
  revokePasskeyUnlock: (credentialId: string) => Promise<void>;
  /** Credential IDs currently enrolled for unlock. */
  enrolledPasskeys: string[];
  lock: () => void;
  addEntry: (entry: Omit<VaultEntry, 'id' | 'created_at' | 'updated_at'>) => Promise<void>;
  updateEntry: (entry: VaultEntry) => Promise<void>;
  deleteEntry: (id: string) => Promise<void>;
  toggleFavorite: (id: string) => Promise<void>;
  addFolder: (name: string) => Promise<VaultFolder>;
  deleteFolder: (id: string) => Promise<void>;
  lastActivityTime: number;
  resetActivityTimer: () => void;
  /**
   * Tells the vault how to read the open edit form, so unsaved typing survives
   * the server ending the session. The reader returns null when nothing has
   * changed. Returns a function that unregisters it.
   */
  registerDraft: (read: () => EntryDraft | null) => () => void;
  /**
   * True while an encrypted draft waits for the account now signed in, or the
   * last one that was, to unlock again.
   */
  draftHeld: boolean;
  /** A draft decrypted by the last unlock, for the edit form to reopen. */
  restoredDraft: EntryDraft | null;
  clearRestoredDraft: () => void;
}

const VaultContext = createContext<VaultContextType | undefined>(undefined);

const AUTO_LOCK_TIMEOUT_MS = 15 * 60 * 1000; // 15 minutes

const EMPTY_VAULT: VaultData = { entries: [], folders: [] };

export function VaultProvider({ children }: { children: ReactNode }) {
  const { token, sessionMode, user, sessionEnded } = useAuth();
  const signedIn = Boolean(token) || sessionMode === 'signer';
  const account = user?.nostr_pubkey || user?.pubkey || user?.id || null;

  const [isLocked, setIsLocked] = useState(true);
  // The unlocked session: the vault's data encryption key plus its envelope.
  // A ref, not state, for the same reason as the version below — a save must
  // read it synchronously. Holding the DEK here means the master password is
  // needed exactly once, at unlock, and is never retained afterwards.
  const sessionRef = useRef<UnlockedVault<VaultData> | null>(null);
  const [vaultData, setVaultData] = useState<VaultData | null>(null);
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  // Optimistic-concurrency version from the server. A ref, not state: saves
  // must read the current value synchronously, and a re-render must not be
  // required for the next save to send the right one.
  const vaultVersionRef = useRef<number>(0);
  const [lastActivityTime, setLastActivityTime] = useState(Date.now());
  // Passkey enrolments, readable from the stored blob without unlocking it, so
  // the lock screen can offer passkey unlock before any key material exists.
  const [enrolledPasskeys, setEnrolledPasskeys] = useState<string[]>([]);
  const lockedBlobRef = useRef<string | null>(null);
  // Counts sign-outs, so an unlock that was under way during one is discarded.
  const signOutsRef = useRef(0);

  const readDraftRef = useRef<(() => EntryDraft | null) | null>(null);
  // The draft as a vault envelope: same data key, same password and passkey
  // wraps, with the draft as its body. Only whoever can open the vault can open
  // it, even if the vault itself was never saved. Memory only, never storage.
  const heldDraftRef = useRef<{ account: string | null; blob: string } | null>(null);
  const [heldFor, setHeldFor] = useState<{ account: string | null } | null>(null);
  // Encrypting the draft, so an unlock right behind it waits and finds it.
  const holdingRef = useRef<Promise<void>>(Promise.resolve());
  // The account signed in now, or the last one that was.
  const ownerRef = useRef<string | null>(null);
  // Someone else may sign in on this page: the draft stays for its owner, but
  // they are not told about it.
  const draftHeld = heldFor !== null && heldFor.account === (signedIn ? account : ownerRef.current);
  const [restoredDraft, setRestoredDraft] = useState<EntryDraft | null>(null);
  const clearRestoredDraft = useCallback(() => setRestoredDraft(null), []);

  const registerDraft = useCallback((read: () => EntryDraft | null) => {
    readDraftRef.current = read;
    return () => {
      if (readDraftRef.current === read) readDraftRef.current = null;
    };
  }, []);

  // Defined before the effects below because the auto-lock effect lists it as a
  // dependency, and a dependency array is evaluated during render — a `const`
  // declared further down would still be in its temporal dead zone.
  const openSession = (session: UnlockedVault<VaultData>) => {
    sessionRef.current = session;
    setVaultData(session.data);
    setIsLocked(false);
    setLastActivityTime(Date.now());
    setEnrolledPasskeys(Object.keys(vaultCrypto.passkeyUnlockSalts(vaultCrypto.serialize(session))));
  };

  const lock = useCallback(() => {
    if (sessionRef.current) {
      // Zero the DEK rather than just dropping the reference.
      vaultCrypto.wipe(sessionRef.current);
      sessionRef.current = null;
    }
    setVaultData(null);
    setRestoredDraft(null);
    setIsLocked(true);
  }, []);

  /** Encrypts a draft under `session`'s key, then wipes the key. */
  const holdDraft = async (
    session: UnlockedVault<VaultData>,
    draft: EntryDraft,
    owner: string | null
  ) => {
    try {
      const sealed = await vaultCrypto.saveVault<unknown>(session, draft);
      heldDraftRef.current = { account: owner, blob: vaultCrypto.serialize(sealed) };
      setHeldFor({ account: owner });
    } catch (error) {
      console.error('Unsaved changes could not be encrypted:', error);
      toast.error('Your unsaved changes could not be kept');
    } finally {
      vaultCrypto.wipe(session);
    }
  };

  /** Decrypts a held draft if it belongs to the account now signed in. */
  const restoreDraft = async (open: (blob: string) => Promise<UnlockedVault<unknown>>) => {
    const signOuts = signOutsRef.current;
    await holdingRef.current;
    const held = heldDraftRef.current;
    if (!held || held.account !== account) return;
    try {
      const opened = await open(held.blob);
      vaultCrypto.wipe(opened);
      if (signOuts !== signOutsRef.current) return;
      heldDraftRef.current = null;
      setHeldFor(null);
      setRestoredDraft(opened.data as EntryDraft);
    } catch (error) {
      console.error('Held draft could not be decrypted:', error);
      toast.error('Your unsaved changes could not be opened. Lock the vault and try your master password.');
    }
  };

  // Signed out, by the user or the server: nothing decrypted may stay behind.
  //
  // A layout effect because the edit form unmounts in this same commit and
  // unregisters its draft in a passive cleanup, which React runs after this.
  useLayoutEffect(() => {
    if (signedIn) {
      ownerRef.current = account;
      return;
    }
    signOutsRef.current += 1;
    const session = sessionRef.current;
    const draft = sessionEnded ? (readDraftRef.current?.() ?? restoredDraft) : null;
    if (session && draft) {
      sessionRef.current = null; // holdDraft wipes it once the draft is sealed
      holdingRef.current = holdDraft(session, draft, ownerRef.current);
    }
    lock();
    setEnrolledPasskeys([]);
    lockedBlobRef.current = null;
    vaultVersionRef.current = 0;
  }, [signedIn, account]);

  // The held draft lives only in this page, so leaving it loses the draft.
  useEffect(() => {
    if (!draftHeld) return;
    const warn = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener('beforeunload', warn);
    return () => window.removeEventListener('beforeunload', warn);
  }, [draftHeld]);

  // Auto-lock after inactivity
  useEffect(() => {
    if (isLocked) return;

    const checkInactivity = () => {
      const now = Date.now();
      if (now - lastActivityTime > AUTO_LOCK_TIMEOUT_MS) {
        lock();
        toast('Vault locked due to inactivity', { icon: '🔒' });
      }
    };

    const interval = setInterval(checkInactivity, 60000); // Check every minute
    return () => clearInterval(interval);
  }, [isLocked, lastActivityTime, lock]);

  // While locked, peek at the stored blob to see whether any passkey is
  // enrolled. This reads only the envelope's wrap metadata — no key material is
  // involved and nothing can be decrypted from it.
  useEffect(() => {
    if (!isLocked || (!token && sessionMode !== 'signer')) return;

    let cancelled = false;
    (async () => {
      try {
        const response = await axios.get('/vault');
        if (cancelled) return;
        const blob: string | null = response.data?.encrypted_data ?? null;
        lockedBlobRef.current = blob;
        setEnrolledPasskeys(Object.keys(vaultCrypto.passkeyUnlockSalts(blob)));
      } catch {
        // No vault yet, or the fetch failed. Passkey unlock stays hidden and
        // the master password path is unaffected.
        if (!cancelled) {
          lockedBlobRef.current = null;
          setEnrolledPasskeys([]);
        }
      }
    })();

    return () => {
      cancelled = true;
    };
  }, [isLocked, token, sessionMode]);

  // Track user activity
  useEffect(() => {
    if (isLocked) return;

    const handleActivity = () => {
      setLastActivityTime(Date.now());
    };

    window.addEventListener('mousemove', handleActivity, { passive: true });
    window.addEventListener('keydown', handleActivity, { passive: true });
    window.addEventListener('click', handleActivity, { passive: true });
    window.addEventListener('scroll', handleActivity, { passive: true });

    return () => {
      window.removeEventListener('mousemove', handleActivity);
      window.removeEventListener('keydown', handleActivity);
      window.removeEventListener('click', handleActivity);
      window.removeEventListener('scroll', handleActivity);
    };
  }, [isLocked]);

  const resetActivityTimer = useCallback(() => {
    setLastActivityTime(Date.now());
  }, []);

  /**
   * Fetches the stored blob and opens it with the master password.
   *
   * Returns null only when the password is wrong; a genuinely absent vault
   * yields a fresh empty one.
   */
  const loadVault = async (password: string): Promise<UnlockedVault<VaultData> | null> => {
    let encryptedData: string | null = null;

    try {
      const response = await axios.get('/vault');
      const { encrypted_data, version } = response.data;

      // The server uses `version` for optimistic concurrency and REQUIRES it
      // back on PUT. It was never read here, so every save omitted it and the
      // API rejected the whole request with 400 — no item could ever be added.
      vaultVersionRef.current = typeof version === 'number' ? version : 0;
      encryptedData = encrypted_data ?? null;
    } catch (error: any) {
      if (error.response?.status !== 404) {
        throw error;
      }
      // No vault exists yet — fall through and create one.
      vaultVersionRef.current = 0;
    }

    try {
      return await vaultCrypto.unlockWithPassword<VaultData>(encryptedData, password, EMPTY_VAULT);
    } catch (error) {
      if (error instanceof vaultCrypto.VaultFormatError) {
        throw error;
      }
      // Any other failure here is a failed unwrap: wrong password, or a blob
      // that no longer authenticates.
      return null;
    }
  };

  /** Persists the current envelope. Assumes `session` is the live session. */
  const persist = async (session: UnlockedVault<VaultData>): Promise<void> => {
    const response = await axios.put('/vault', {
      encrypted_data: vaultCrypto.serialize(session),
      version: vaultVersionRef.current,
    });
    // Track the server's new version so consecutive saves in one session do
    // not send a stale one. Without this only the first save would line up.
    if (typeof response.data?.version === 'number') {
      vaultVersionRef.current = response.data.version;
    }
  };

  const saveVault = async (data: VaultData): Promise<void> => {
    const session = sessionRef.current;
    if (!session) {
      throw new Error('Vault is locked');
    }

    setSaving(true);
    try {
      // Re-encrypts the body under the existing DEK — no scrypt, and every
      // enrolled unlock factor survives untouched.
      const updated = await vaultCrypto.saveVault(session, data);
      await persist(updated);
      // Locked or signed out meanwhile: do not bring decrypted data back.
      if (sessionRef.current?.dek !== session.dek) return;
      sessionRef.current = updated;
      setVaultData(data);
    } finally {
      setSaving(false);
    }
  };

  const unlock = async (password: string): Promise<boolean> => {
    if (!token && sessionMode !== 'signer') {
      toast.error('Please log in first');
      return false;
    }

    const signOuts = signOutsRef.current;
    setLoading(true);
    try {
      const session = await loadVault(password);

      if (session === null) {
        toast.error('Invalid master password');
        return false;
      }
      if (signOuts !== signOutsRef.current) {
        vaultCrypto.wipe(session);
        return false;
      }

      openSession(session);
      await restoreDraft((blob) => vaultCrypto.unlockWithPassword<unknown>(blob, password, null));

      if (session.migrated) {
        // The vault was still in the v1 format. It has been re-keyed in memory;
        // write it back now so the upgrade is not repeated on every unlock and
        // so a passkey can be enrolled against it. Failure is non-fatal — the
        // v1 blob on the server is untouched and still opens with this
        // password, so the migration simply retries next time.
        try {
          await persist(session);
          toast.success('Vault unlocked and upgraded to authenticated encryption');
        } catch (error) {
          console.error('Vault format upgrade could not be saved:', error);
          toast('Vault unlocked — encryption upgrade will retry next time', { icon: '⚠️' });
        }
      } else {
        toast.success('Vault unlocked');
      }
      return true;
    } catch (error: any) {
      console.error('Unlock error:', error);
      toast.error(
        error instanceof vaultCrypto.VaultFormatError
          ? 'This vault is in an unrecognised format'
          : 'Failed to unlock vault'
      );
      return false;
    } finally {
      setLoading(false);
    }
  };

  const unlockWithPasskey = async (): Promise<boolean> => {
    if (!token && sessionMode !== 'signer') {
      toast.error('Please log in first');
      return false;
    }

    const signOuts = signOutsRef.current;
    setLoading(true);
    try {
      // Prefer the blob the lock-screen effect already fetched; fall back to a
      // fresh read if it is not there yet.
      let blob = lockedBlobRef.current;
      if (!blob) {
        const response = await axios.get('/vault');
        blob = response.data?.encrypted_data ?? null;
        vaultVersionRef.current =
          typeof response.data?.version === 'number' ? response.data.version : 0;
        lockedBlobRef.current = blob;
      }

      const salts = vaultCrypto.passkeyUnlockSalts(blob);
      if (!blob || Object.keys(salts).length === 0) {
        toast.error('No passkey is enrolled for this vault');
        return false;
      }

      // One assertion: the authenticator evaluates the PRF and we derive the
      // key-encryption key from the result. The signature itself is discarded.
      const { credentialId, prfOutput } = await evaluatePrf(salts);
      const session = await vaultCrypto.unlockWithPrf<VaultData>(blob, credentialId, prfOutput);

      // Re-read the version: the peek effect does not record it.
      const current = await axios.get('/vault');
      vaultVersionRef.current =
        typeof current.data?.version === 'number' ? current.data.version : vaultVersionRef.current;

      if (signOuts !== signOutsRef.current) {
        vaultCrypto.wipe(session);
        return false;
      }
      openSession(session);
      await restoreDraft((held) => vaultCrypto.unlockWithPrf<unknown>(held, credentialId, prfOutput));
      toast.success('Vault unlocked with passkey');
      return true;
    } catch (error: any) {
      if (error instanceof PrfCancelledError) {
        // User dismissed the prompt — not an error worth shouting about.
        return false;
      }
      console.error('Passkey unlock error:', error);
      toast.error(
        error instanceof PrfUnsupportedError || error instanceof vaultCrypto.VaultFormatError
          ? error.message
          : 'Passkey unlock failed — use your master password'
      );
      return false;
    } finally {
      setLoading(false);
    }
  };

  const enrollPasskeyUnlock = async (credentialId: string, label?: string): Promise<void> => {
    const session = sessionRef.current;
    if (!session) {
      throw new Error('Unlock the vault before enrolling a passkey');
    }

    const salt = vaultCrypto.newPrfSalt();
    const prfOutput = await evaluatePrfForCredential(credentialId, salt);

    // Wraps the existing DEK for this passkey. The vault body is not touched,
    // and the master password wrap stays exactly as it was.
    const updated = await vaultCrypto.enrollPasskey(session, credentialId, salt, prfOutput, label);
    await persist(updated);
    if (sessionRef.current?.dek !== session.dek) return;
    sessionRef.current = updated;
    setEnrolledPasskeys(Object.keys(vaultCrypto.passkeyUnlockSalts(vaultCrypto.serialize(updated))));
  };

  const revokePasskeyUnlock = async (credentialId: string): Promise<void> => {
    const session = sessionRef.current;
    if (!session) {
      throw new Error('Unlock the vault before changing passkey unlock');
    }

    const updated = vaultCrypto.revokePasskey(session, credentialId);
    await persist(updated);
    if (sessionRef.current?.dek !== session.dek) return;
    sessionRef.current = updated;
    setEnrolledPasskeys(Object.keys(vaultCrypto.passkeyUnlockSalts(vaultCrypto.serialize(updated))));
  };

  /**
   * The vault as of the last save. Changes start from this and not from the
   * `vaultData` state, which a caller making several in a row sees unchanged
   * until React renders, so each would overwrite the one before.
   */
  const openVault = (): VaultData => {
    if (!sessionRef.current) {
      throw new Error('Vault is locked');
    }
    return sessionRef.current.data;
  };

  const addEntry = async (entryData: Omit<VaultEntry, 'id' | 'created_at' | 'updated_at'>): Promise<void> => {
    const current = openVault();

    const now = new Date().toISOString();
    const entry: VaultEntry = {
      ...entryData,
      id: crypto.randomUUID(),
      created_at: now,
      updated_at: now,
    };

    const updatedData = {
      ...current,
      entries: [...current.entries, entry],
    };

    await saveVault(updatedData);
    toast.success('Item added');
    resetActivityTimer();
  };

  const updateEntry = async (entry: VaultEntry): Promise<void> => {
    const current = openVault();

    const updatedEntry = {
      ...entry,
      updated_at: new Date().toISOString(),
    };

    const updatedData = {
      ...current,
      entries: current.entries.map((e) => (e.id === entry.id ? updatedEntry : e)),
    };

    await saveVault(updatedData);
    toast.success('Item updated');
    resetActivityTimer();
  };

  const deleteEntry = async (id: string): Promise<void> => {
    const current = openVault();

    const updatedData = {
      ...current,
      entries: current.entries.filter((e) => e.id !== id),
    };

    await saveVault(updatedData);
    toast.success('Item deleted');
    resetActivityTimer();
  };

  const toggleFavorite = async (id: string): Promise<void> => {
    const current = openVault();

    const entry = current.entries.find((e) => e.id === id);
    if (!entry) return;

    const updatedEntry = {
      ...entry,
      favorite: !entry.favorite,
      updated_at: new Date().toISOString(),
    };

    const updatedData = {
      ...current,
      entries: current.entries.map((e) => (e.id === id ? updatedEntry : e)),
    };

    await saveVault(updatedData);
    resetActivityTimer();
  };

  const addFolder = async (name: string): Promise<VaultFolder> => {
    const current = openVault();

    const folder: VaultFolder = {
      id: crypto.randomUUID(),
      name,
      created_at: new Date().toISOString(),
    };

    const updatedData = {
      ...current,
      folders: [...current.folders, folder],
    };

    await saveVault(updatedData);
    toast.success('Folder created');
    resetActivityTimer();
    return folder;
  };

  const deleteFolder = async (id: string): Promise<void> => {
    const current = openVault();

    // Move all entries from this folder to no folder
    const updatedEntries = current.entries.map((e) =>
      e.folder_id === id ? { ...e, folder_id: undefined } : e
    );

    const updatedData = {
      ...current,
      entries: updatedEntries,
      folders: current.folders.filter((f) => f.id !== id),
    };

    await saveVault(updatedData);
    toast.success('Folder deleted');
    resetActivityTimer();
  };

  const value: VaultContextType = {
    isLocked,
    vaultData,
    loading,
    saving,
    unlock,
    unlockWithPasskey,
    passkeyUnlockAvailable: enrolledPasskeys.length > 0,
    enrollPasskeyUnlock,
    revokePasskeyUnlock,
    enrolledPasskeys,
    lock,
    addEntry,
    updateEntry,
    deleteEntry,
    toggleFavorite,
    addFolder,
    deleteFolder,
    lastActivityTime,
    resetActivityTimer,
    registerDraft,
    draftHeld,
    restoredDraft,
    clearRestoredDraft,
  };

  return <VaultContext.Provider value={value}>{children}</VaultContext.Provider>;
}

export function useVault() {
  const context = useContext(VaultContext);
  if (context === undefined) {
    throw new Error('useVault must be used within a VaultProvider');
  }
  return context;
}
