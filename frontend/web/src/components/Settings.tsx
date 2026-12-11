import React, { useState, useEffect } from 'react';
import { useAuth } from '../contexts/AuthContext';
import { useVault } from '../contexts/VaultContext';
import { useConfirmIdentity } from '../contexts/ReauthContext';
import type { DeletionImpact } from '../contexts/AuthContext';
import { PrfCancelledError, PrfUnsupportedError } from '../crypto/prf';
import { canonicalCredentialId } from '../crypto/vault';
import { Shield, Key, Zap, CheckCircle, AlertCircle, Search, ArrowLeft, Fingerprint, Plus, Trash2, Edit2, X, Mail } from 'lucide-react';
import { Link, useNavigate } from 'react-router-dom';
import toast from 'react-hot-toast';

interface WebAuthnCredential {
  id: string;
  credential_id: string;
  name: string;
  created_at: string;
  last_used_at?: string;
  backup_eligible: boolean;
  backup_state: boolean;
}

export default function Settings() {
  const { user, sessionMode, deleteAccount, accountDeletionImpact, verifyNIP05, lookupNIP05, registerWebAuthnCredential, listWebAuthnCredentials, deleteWebAuthnCredential, updateWebAuthnCredential, isWebAuthnAvailable } = useAuth();
  const [registering, setRegistering] = useState(false);
  const [nip05Busy, setNip05Busy] = useState(false);
  const [nip05Input, setNip05Input] = useState('');
  const [lookupResult, setLookupResult] = useState<{
    nip05_address: string;
    pubkey: string;
    relays: string[];
  } | null>(null);
  const [lookupError, setLookupError] = useState<string | null>(null);
  const [credentials, setCredentials] = useState<WebAuthnCredential[]>([]);
  const [loadingCredentials, setLoadingCredentials] = useState(false);
  const [newCredentialName, setNewCredentialName] = useState('');
  const [showAddPasskey, setShowAddPasskey] = useState(false);
  const [editingCredential, setEditingCredential] = useState<string | null>(null);
  const [editName, setEditName] = useState('');
  const confirmIdentity = useConfirmIdentity();
  const { isLocked, enrolledPasskeys, enrollPasskeyUnlock, revokePasskeyUnlock } = useVault();
  const [busyCredential, setBusyCredential] = useState<string | null>(null);
  const [deleteConfirmText, setDeleteConfirmText] = useState('');
  const [deleting, setDeleting] = useState(false);
  const [impact, setImpact] = useState<DeletionImpact | null>(null);
  const [impactAcknowledged, setImpactAcknowledged] = useState(false);
  const othersLose = !!impact && (impact.teams.length > 0 || impact.shared_folders.length > 0);

  const loadImpact = async () => {
    try {
      setImpact(await accountDeletionImpact());
      setImpactAcknowledged(false);
    } catch {
      setImpact(null);
    }
  };

  useEffect(() => {
    if (deleteConfirmText === 'DELETE') loadImpact();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [deleteConfirmText === 'DELETE']);
  const navigate = useNavigate();

  const handleDeleteAccount = async () => {
    if (deleteConfirmText !== 'DELETE' || !impact || (othersLose && !impactAcknowledged)) return;
    setDeleting(true);
    try {
      const proof = await confirmIdentity('delete_account');
      if (!proof) return;
      await deleteAccount(proof, {
        acknowledged_teams: impact.teams.map((t) => t.id),
        acknowledged_shared_folders: impact.shared_folders.map((f) => f.id),
      });
      navigate('/login', { replace: true });
    } catch (error: any) {
      // Something changed since the list was shown: show the new list.
      if (error?.response?.data?.code === 'ACKNOWLEDGE_SHARED_LOSS') {
        setImpact(error.response.data.impact);
        setImpactAcknowledged(false);
      }
    } finally {
      setDeleting(false);
    }
  };

  const isNostrUser = user?.auth_method === 'nostr' || user?.nostr_pubkey;
  // Profiles stored before auth_method was set carry only a pubkey.
  const authMethod = user?.auth_method || (user?.nostr_pubkey || user?.pubkey ? 'nostr' : 'email');

  /**
   * Enrols a passkey as a vault unlock factor.
   *
   * Distinct from registering the passkey itself: that proves identity to the
   * server, this wraps the vault's data key for the authenticator so the
   * passkey can actually decrypt. It needs the vault open, because the key
   * being wrapped only exists while unlocked.
   */
  const handleEnableVaultUnlock = async (credentialId: string, name: string) => {
    setBusyCredential(credentialId);
    try {
      await enrollPasskeyUnlock(credentialId, name);
      toast.success(`"${name}" can now unlock your vault`);
    } catch (error: any) {
      if (error instanceof PrfCancelledError) {
        return; // User dismissed the prompt.
      }
      toast.error(
        error instanceof PrfUnsupportedError
          ? error.message
          : error?.message || 'Could not enable vault unlock for this passkey'
      );
    } finally {
      setBusyCredential(null);
    }
  };

  const handleDisableVaultUnlock = async (credentialId: string) => {
    setBusyCredential(credentialId);
    try {
      await revokePasskeyUnlock(credentialId);
      toast.success('Passkey can no longer unlock your vault');
    } catch (error: any) {
      toast.error(error?.message || 'Could not disable vault unlock');
    } finally {
      setBusyCredential(null);
    }
  };

  useEffect(() => {
    if (isWebAuthnAvailable) {
      loadCredentials();
    }
  }, [isWebAuthnAvailable]);

  const loadCredentials = async () => {
    try {
      setLoadingCredentials(true);
      const creds = await listWebAuthnCredentials();
      setCredentials(creds);
    } catch (error) {
      // Error handled in context
    } finally {
      setLoadingCredentials(false);
    }
  };

  const handleAddPasskey = async () => {
    if (!newCredentialName.trim()) {
      toast.error('Please enter a name for your passkey');
      return;
    }

    setRegistering(true);
    try {
      const proof = await confirmIdentity('add_passkey');
      if (!proof) return;
      await registerWebAuthnCredential(newCredentialName.trim(), proof);
      setNewCredentialName('');
      setShowAddPasskey(false);
      await loadCredentials();
    } catch (error) {
      // Error handled in context
    } finally {
      setRegistering(false);
    }
  };

  const handleDeleteCredential = async (credentialId: string) => {
    if (!window.confirm('Are you sure you want to remove this passkey?')) {
      return;
    }

    try {
      const proof = await confirmIdentity('remove_passkey');
      if (!proof) return;
      await deleteWebAuthnCredential(credentialId, proof);
      await loadCredentials();
    } catch (error) {
      // Error handled in context
    }
  };

  const handleUpdateCredential = async (credentialId: string) => {
    if (!editName.trim()) {
      toast.error('Please enter a name');
      return;
    }

    try {
      await updateWebAuthnCredential(credentialId, editName.trim());
      setEditingCredential(null);
      setEditName('');
      await loadCredentials();
    } catch (error) {
      // Error handled in context
    }
  };

  const formatDate = (dateStr: string): string => {
    return new Date(dateStr).toLocaleDateString('en-US', {
      year: 'numeric',
      month: 'short',
      day: 'numeric',
    });
  };

  const handleLookup = async () => {
    if (!nip05Input || !nip05Input.includes('@')) {
      toast.error('Please enter a valid NIP-05 address (e.g., alice@domain.com)');
      return;
    }

    setLookupError(null);
    setLookupResult(null);

    setNip05Busy(true);
    try {
      const result = await lookupNIP05(nip05Input);
      setLookupResult(result);

      // Check if pubkey matches user's pubkey
      if (user?.nostr_pubkey && result.pubkey !== user.nostr_pubkey) {
        setLookupError('This NIP-05 address resolves to a different pubkey than yours');
      }
    } catch (error: any) {
      setLookupError(error.response?.data?.error || 'Lookup failed');
    } finally {
      setNip05Busy(false);
    }
  };

  const handleVerify = async () => {
    if (!nip05Input || !nip05Input.includes('@')) {
      toast.error('Please enter a valid NIP-05 address');
      return;
    }

    setNip05Busy(true);
    try {
      await verifyNIP05(nip05Input);
      setNip05Input('');
      setLookupResult(null);
    } catch (error) {
      // Error handled in context
    } finally {
      setNip05Busy(false);
    }
  };

  const formatPubkey = (pubkey: string): string => {
    if (!pubkey || pubkey.length < 16) return pubkey;
    return `${pubkey.slice(0, 8)}...${pubkey.slice(-8)}`;
  };

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className="flex items-center space-x-4">
        <Link to="/" className="p-2 hover:bg-cloistr-bg-hover rounded-md transition-colors">
          <ArrowLeft className="h-5 w-5" />
        </Link>
        <div>
          <h1 className="text-2xl font-bold text-cloistr-text">Settings</h1>
          <p className="text-cloistr-text-muted">Manage your account and identity</p>
        </div>
      </div>

      {/* Identity Section */}
      <div className="card">
        <div className="card-header">
          <div className="flex items-center space-x-2">
            <Shield className="h-5 w-5 text-cloistr-primary-text" />
            <h2 className="card-title">Identity</h2>
          </div>
          <p className="card-description">Your authentication methods and verified identities</p>
        </div>

        <div className="card-content space-y-4">
          {/* Current Auth Method */}
          <div className="p-4 bg-cloistr-bg-hover/50 rounded-lg">
            <div className="flex items-center justify-between">
              <div>
                <p className="text-sm font-medium">Authentication Method</p>
                <p className="text-sm text-cloistr-text-muted capitalize">
                  {authMethod}
                </p>
              </div>
              <div className="flex items-center space-x-2">
                {authMethod === 'nostr' && <Key className="h-5 w-5 text-cloistr-primary-text" />}
                {authMethod === 'lightning_address' && <Zap className="h-5 w-5 text-cloistr-warning" />}
                {authMethod === 'email' && <Mail className="h-5 w-5 text-cloistr-info" />}
              </div>
            </div>
          </div>

          {/* Nostr Pubkey */}
          {user?.nostr_pubkey && (
            <div className="p-4 bg-cloistr-bg-hover/50 rounded-lg">
              <p className="text-sm font-medium mb-1">Nostr Public Key</p>
              <code className="text-xs text-cloistr-text-muted break-all">
                {user.nostr_pubkey}
              </code>
            </div>
          )}

          {/* Lightning Address */}
          {user?.lightning_address && (
            <div className="p-4 bg-cloistr-bg-hover/50 rounded-lg">
              <div className="flex items-center justify-between">
                <div>
                  <p className="text-sm font-medium">Lightning Address</p>
                  <p className="text-sm text-cloistr-text-muted">{user.lightning_address}</p>
                </div>
                <Zap className="h-5 w-5 text-cloistr-warning" />
              </div>
            </div>
          )}

          {/* Verified NIP-05 */}
          {user?.nip05_address && (
            <div className="p-4 bg-cloistr-success/10 border border-cloistr-success/20 rounded-lg">
              <div className="flex items-center justify-between">
                <div>
                  <p className="text-sm font-medium text-cloistr-success">Verified NIP-05</p>
                  <p className="text-sm text-cloistr-success">{user.nip05_address}</p>
                </div>
                <CheckCircle className="h-5 w-5 text-cloistr-success" />
              </div>
            </div>
          )}
        </div>
      </div>

      {/* Passkeys Section */}
      {isWebAuthnAvailable && (
        <div className="card">
          <div className="card-header">
            <div className="flex items-center justify-between">
              <div className="flex items-center space-x-2">
                <Fingerprint className="h-5 w-5 text-cloistr-primary-text" />
                <h2 className="card-title">Passkeys</h2>
              </div>
              {!showAddPasskey && (
                <button
                  onClick={() => setShowAddPasskey(true)}
                  className="btn-secondary text-sm"
                >
                  <Plus className="h-4 w-4 mr-1" />
                  Add Passkey
                </button>
              )}
            </div>
            <p className="card-description">
              Manage your passwordless authentication methods
            </p>
          </div>

          <div className="card-content space-y-4">
            {/* Add Passkey Form */}
            {showAddPasskey && (
              <div className="p-4 bg-cloistr-primary/5 border border-cloistr-primary/20 rounded-lg space-y-3">
                <div className="flex items-center justify-between">
                  <h4 className="text-sm font-medium">Register New Passkey</h4>
                  <button
                    onClick={() => {
                      setShowAddPasskey(false);
                      setNewCredentialName('');
                    }}
                    className="text-cloistr-text-muted hover:text-cloistr-text"
                  >
                    <X className="h-4 w-4" />
                  </button>
                </div>
                <div>
                  <label className="text-sm text-cloistr-text-muted mb-1 block">
                    Passkey Name
                  </label>
                  <input
                    type="text"
                    value={newCredentialName}
                    onChange={(e) => setNewCredentialName(e.target.value)}
                    placeholder="e.g., MacBook Touch ID, iPhone, YubiKey"
                    className="input w-full"
                  />
                </div>
                <button
                  onClick={handleAddPasskey}
                  disabled={registering || !newCredentialName.trim()}
                  className="btn-primary w-full"
                >
                  {registering ? 'Registering...' : 'Register Passkey'}
                </button>
              </div>
            )}

            {/* Credentials List */}
            {loadingCredentials ? (
              <div className="text-center py-4 text-cloistr-text-muted">
                Loading passkeys...
              </div>
            ) : credentials.length === 0 ? (
              <div className="text-center py-4">
                <Fingerprint className="h-8 w-8 mx-auto text-cloistr-text-muted mb-2" />
                <p className="text-sm text-cloistr-text-muted">
                  No passkeys registered yet. Add a passkey for faster, passwordless login.
                </p>
              </div>
            ) : (
              <div className="space-y-2">
                {credentials.map((cred) => (
                  <div
                    key={cred.id}
                    className="p-3 bg-cloistr-bg-hover/50 rounded-lg flex items-center justify-between"
                  >
                    <div className="flex-1">
                      {editingCredential === cred.credential_id ? (
                        <div className="flex items-center space-x-2">
                          <input
                            type="text"
                            value={editName}
                            onChange={(e) => setEditName(e.target.value)}
                            className="input text-sm flex-1"
                            autoFocus
                          />
                          <button
                            onClick={() => handleUpdateCredential(cred.credential_id)}
                            className="btn-primary text-xs py-1 px-2"
                          >
                            Save
                          </button>
                          <button
                            onClick={() => {
                              setEditingCredential(null);
                              setEditName('');
                            }}
                            className="text-cloistr-text-muted hover:text-cloistr-text"
                          >
                            <X className="h-4 w-4" />
                          </button>
                        </div>
                      ) : (
                        <>
                          <div className="flex items-center space-x-2">
                            <Fingerprint className="h-4 w-4 text-cloistr-text-muted" />
                            <span className="font-medium text-sm">{cred.name}</span>
                            {cred.backup_eligible && (
                              <span className="text-xs bg-cloistr-info/10 text-cloistr-info px-1.5 py-0.5 rounded">
                                Synced
                              </span>
                            )}
                          </div>
                          <div className="text-xs text-cloistr-text-muted mt-1">
                            Added {formatDate(cred.created_at)}
                            {cred.last_used_at && ` • Last used ${formatDate(cred.last_used_at)}`}
                          </div>
                          <div className="mt-2">
                            {enrolledPasskeys.includes(canonicalCredentialId(cred.credential_id)) ? (
                              <div className="flex items-center gap-2">
                                <span className="text-xs bg-cloistr-success/10 text-cloistr-success px-1.5 py-0.5 rounded">
                                  Unlocks vault
                                </span>
                                <button
                                  onClick={() => handleDisableVaultUnlock(cred.credential_id)}
                                  disabled={busyCredential === cred.credential_id || isLocked}
                                  className="text-xs text-cloistr-text-muted hover:text-cloistr-error disabled:opacity-50"
                                >
                                  Disable
                                </button>
                              </div>
                            ) : (
                              <button
                                onClick={() => handleEnableVaultUnlock(cred.credential_id, cred.name)}
                                disabled={busyCredential === cred.credential_id || isLocked}
                                className="text-xs text-cloistr-primary-text hover:underline disabled:opacity-50"
                                title={
                                  isLocked
                                    ? 'Unlock your vault first'
                                    : 'Use this passkey to unlock the vault, not just to sign in'
                                }
                              >
                                {busyCredential === cred.credential_id
                                  ? 'Waiting for authenticator…'
                                  : 'Use to unlock vault'}
                              </button>
                            )}
                          </div>
                        </>
                      )}
                    </div>
                    {editingCredential !== cred.credential_id && (
                      <div className="flex items-center space-x-1">
                        <button
                          onClick={() => {
                            setEditingCredential(cred.credential_id);
                            setEditName(cred.name);
                          }}
                          className="p-1.5 text-cloistr-text-muted hover:text-cloistr-text rounded"
                          title="Rename"
                        >
                          <Edit2 className="h-4 w-4" />
                        </button>
                        <button
                          onClick={() => handleDeleteCredential(cred.credential_id)}
                          className="p-1.5 text-cloistr-text-muted hover:text-cloistr-error rounded"
                          title="Remove"
                        >
                          <Trash2 className="h-4 w-4" />
                        </button>
                      </div>
                    )}
                  </div>
                ))}
              </div>
            )}

            <div className="bg-cloistr-bg-hover/50 p-3 rounded-lg">
              <p className="text-xs text-cloistr-text-muted">
                <strong>Tip:</strong> Passkeys use your device's built-in authentication (Face ID, Touch ID, Windows Hello)
                or hardware security keys for secure, passwordless login.
              </p>
            </div>
          </div>
        </div>
      )}

      {/* NIP-05 Verification Section */}
      {isNostrUser && (
        <div className="card">
          <div className="card-header">
            <div className="flex items-center space-x-2">
              <Key className="h-5 w-5 text-cloistr-primary-text" />
              <h2 className="card-title">NIP-05 Verification</h2>
            </div>
            <p className="card-description">
              Link a human-readable identifier to your Nostr pubkey (e.g., alice@domain.com)
            </p>
          </div>

          <div className="card-content space-y-4">
            <div className="bg-cloistr-bg-hover/50 p-4 rounded-lg">
              <h4 className="text-sm font-medium mb-2">What is NIP-05?</h4>
              <p className="text-sm text-cloistr-text-muted">
                NIP-05 allows you to verify that you own an internet identifier (like alice@domain.com).
                The domain owner publishes your Nostr pubkey at a well-known URL, proving the link between
                your human-readable address and your cryptographic identity.
              </p>
            </div>

            {/* NIP-05 Input */}
            <div className="space-y-2">
              <label className="text-sm font-medium">NIP-05 Address</label>
              <div className="flex space-x-2">
                <input
                  type="text"
                  value={nip05Input}
                  onChange={(e) => setNip05Input(e.target.value)}
                  placeholder="alice@domain.com"
                  className="input flex-1"
                />
                <button
                  onClick={handleLookup}
                  disabled={nip05Busy || !nip05Input}
                  className="btn-secondary"
                  title="Look up this NIP-05 address"
                >
                  <Search className="h-4 w-4" />
                </button>
              </div>
              <p className="text-xs text-cloistr-text-muted">
                Enter a NIP-05 address to look up, then verify if it matches your pubkey
              </p>
            </div>

            {/* Lookup Result */}
            {lookupResult && (
              <div className="p-4 bg-cloistr-bg-hover/50 rounded-lg space-y-3">
                <div className="flex items-center space-x-2">
                  <CheckCircle className="h-4 w-4 text-cloistr-success" />
                  <span className="text-sm font-medium">NIP-05 Found</span>
                </div>

                <div className="space-y-2 text-sm">
                  <div>
                    <span className="text-cloistr-text-muted">Address: </span>
                    <span className="font-mono">{lookupResult.nip05_address}</span>
                  </div>
                  <div>
                    <span className="text-cloistr-text-muted">Pubkey: </span>
                    <code className="text-xs">{formatPubkey(lookupResult.pubkey)}</code>
                  </div>
                  {lookupResult.relays && lookupResult.relays.length > 0 && (
                    <div>
                      <span className="text-cloistr-text-muted">Relays: </span>
                      <span className="text-xs">{lookupResult.relays.length} configured</span>
                    </div>
                  )}
                </div>

                {/* Pubkey match check */}
                {user?.nostr_pubkey && (
                  <div className={`p-2 rounded ${
                    lookupResult.pubkey === user.nostr_pubkey
                      ? 'bg-cloistr-success/10 text-cloistr-success'
                      : 'bg-cloistr-error/10 text-cloistr-error'
                  }`}>
                    <div className="flex items-center space-x-2 text-sm">
                      {lookupResult.pubkey === user.nostr_pubkey ? (
                        <>
                          <CheckCircle className="h-4 w-4" />
                          <span>Pubkey matches your account</span>
                        </>
                      ) : (
                        <>
                          <AlertCircle className="h-4 w-4" />
                          <span>Pubkey does not match your account</span>
                        </>
                      )}
                    </div>
                  </div>
                )}
              </div>
            )}

            {/* Lookup Error */}
            {lookupError && (
              <div className="p-4 bg-cloistr-error/10 border border-cloistr-error/20 rounded-lg">
                <div className="flex items-center space-x-2 text-cloistr-error">
                  <AlertCircle className="h-4 w-4" />
                  <span className="text-sm">{lookupError}</span>
                </div>
              </div>
            )}

            {/* Verify Button */}
            <button
              onClick={handleVerify}
              disabled={nip05Busy || !nip05Input || !lookupResult || lookupResult.pubkey !== user?.nostr_pubkey}
              className="btn-primary w-full"
            >
              {nip05Busy ? 'Verifying...' : 'Verify & Link NIP-05'}
            </button>

            {!user?.nip05_address && (
              <p className="text-xs text-cloistr-text-muted text-center">
                Once verified, your NIP-05 address will be displayed as your identity
              </p>
            )}
          </div>
        </div>
      )}

      {/* Non-Nostr User Message */}
      {!isNostrUser && (
        <div className="card">
          <div className="card-header">
            <div className="flex items-center space-x-2">
              <Key className="h-5 w-5 text-cloistr-text-muted" />
              <h2 className="card-title text-cloistr-text-muted">NIP-05 Verification</h2>
            </div>
          </div>
          <div className="card-content">
            <div className="p-4 bg-cloistr-bg-hover/50 rounded-lg text-center">
              <p className="text-sm text-cloistr-text-muted">
                NIP-05 verification is available for Nostr users.
                Sign in with your Nostr key to verify a NIP-05 address.
              </p>
            </div>
          </div>
        </div>
      )}

      <div className="card border border-red-500/40">
        <div className="card-header">
          <div className="flex items-center space-x-2">
            <Trash2 className="h-5 w-5 text-red-500" />
            <h2 className="card-title">Delete account</h2>
          </div>
        </div>
        <div className="card-content space-y-3">
          <p className="text-sm text-cloistr-text-muted">
            This permanently deletes your Vault account and everything stored in it: all items,
            folders, attachments, passkeys and recovery codes. It cannot be undone. If you want to
            keep your items, use <strong>Export vault</strong> on the{' '}
            <Link to="/" className="underline">dashboard</Link> first.
          </p>
          {sessionMode === 'signer' && (
            <p className="text-sm text-cloistr-text-muted">
              Your Cloistr sign-in is separate and is not deleted. If you open Vault with it again,
              you start with a new, empty vault.
            </p>
          )}
          <label htmlFor="delete-confirm" className="block text-sm">
            Type <strong>DELETE</strong> to confirm
          </label>
          <input
            id="delete-confirm"
            className="input w-full"
            value={deleteConfirmText}
            onChange={(e) => setDeleteConfirmText(e.target.value)}
            autoComplete="off"
          />
          {othersLose && impact && (
            <div className="rounded-lg border border-red-500/40 p-3 space-y-2 text-sm" data-testid="deletion-impact">
              <p className="font-medium">Other people will lose these too:</p>
              <ul className="list-disc pl-5 space-y-1">
                {impact.teams.map((t) => (
                  <li key={t.id}>
                    Team <strong>{t.name}</strong>: deleted for {t.other_members} other{' '}
                    {t.other_members === 1 ? 'member' : 'members'}
                    {t.shared_folders > 0 &&
                      `, with the ${t.shared_folders} ${t.shared_folders === 1 ? 'folder' : 'folders'} shared in it`}
                  </li>
                ))}
                {impact.shared_folders.map((f) => (
                  <li key={f.id}>
                    Shared folder <strong>{f.folder_name}</strong>
                    {f.team_name ? ` (in team ${f.team_name})` : ''}: {f.other_people}{' '}
                    {f.other_people === 1 ? 'person loses' : 'people lose'} access
                  </li>
                ))}
              </ul>
              <label className="flex items-start gap-2">
                <input
                  type="checkbox"
                  checked={impactAcknowledged}
                  onChange={(e) => setImpactAcknowledged(e.target.checked)}
                />
                <span>I understand these are removed for everyone listed</span>
              </label>
            </div>
          )}
          <button
            onClick={handleDeleteAccount}
            disabled={deleteConfirmText !== 'DELETE' || deleting || !impact || (othersLose && !impactAcknowledged)}
            className="btn-primary w-full bg-red-600 hover:bg-red-700"
          >
            {deleting ? 'Deleting…' : 'Delete my account'}
          </button>
        </div>
      </div>
    </div>
  );
}
