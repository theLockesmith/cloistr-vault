import axios from 'axios';
import { deriveAuthKey, normalizeEmail } from '../crypto/vault';
import { base64UrlToBytes, bytesToBase64Url } from '../crypto/encoding';

/**
 * Confirming it's the user before a change to how the account is signed in to
 * or recovered. Each function proves one method the account already has and
 * returns a proof: single use, valid five minutes, sent with the change.
 */

export type ReauthMethod = 'email' | 'nostr' | 'passkey';

/** What a proof is for. The server accepts it for that action only. */
export type ReauthAction = 'add_passkey' | 'remove_passkey' | 'regenerate_recovery_codes' | 'delete_account';

/** Request config that attaches a proof. */
export const withProof = (proof: string) => ({ headers: { 'X-Reauth-Proof': proof } });

const submit = async (body: Record<string, unknown>): Promise<string> =>
  (await axios.post('/auth/reauth', body)).data.proof;

export async function reauthMethods(): Promise<ReauthMethod[]> {
  return (await axios.get('/auth/reauth/methods')).data.methods;
}

export async function proveWithPassword(email: string, password: string, action: ReauthAction): Promise<string> {
  return submit({ method: 'email', action, auth_key: await deriveAuthKey(normalizeEmail(email), password) });
}

export async function proveWithPasskey(action: ReauthAction): Promise<string> {
  const { publicKey } = (await axios.post('/auth/reauth/passkey/begin')).data;
  const credential = (await navigator.credentials.get({
    publicKey: {
      ...publicKey,
      challenge: base64UrlToBytes(publicKey.challenge),
      allowCredentials: publicKey.allowCredentials?.map((c: any) => ({ ...c, id: base64UrlToBytes(c.id) })),
    },
  })) as PublicKeyCredential | null;
  if (!credential) throw new Error('No passkey was used');
  const response = credential.response as AuthenticatorAssertionResponse;
  const encode = (b: ArrayBuffer) => bytesToBase64Url(new Uint8Array(b));
  return submit({
    method: 'passkey',
    action,
    credential: {
      id: credential.id,
      rawId: encode(credential.rawId),
      type: credential.type,
      response: {
        authenticatorData: encode(response.authenticatorData),
        clientDataJSON: encode(response.clientDataJSON),
        signature: encode(response.signature),
        userHandle: response.userHandle ? encode(response.userHandle) : null,
      },
    },
  });
}

/** Names the site a signed event is for; the server refuses any other. */
export const ORIGIN_EVENT_TAG = 'cloistr-vault-origin';

export interface EventSigner {
  getPublicKey(): Promise<string>;
  signEvent(event: any): Promise<unknown>;
}

export async function proveWithNostr(signer: EventSigner, action: ReauthAction): Promise<string> {
  const { challenge, tag } = (await axios.post('/auth/reauth/nostr/challenge')).data;
  const signed = await signer.signEvent({
    kind: 22242,
    pubkey: await signer.getPublicKey(),
    created_at: Math.floor(Date.now() / 1000),
    tags: [['challenge', challenge], [tag, '1'], [ORIGIN_EVENT_TAG, window.location.origin]],
    content: '',
  });
  return submit({ method: 'nostr', action, signed_event: JSON.stringify(signed) });
}
