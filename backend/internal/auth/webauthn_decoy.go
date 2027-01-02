package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
)

// Passkey sign-in by email is open to anybody, so an address without a passkey
// gets a challenge too, naming a credential that does not exist. The made-up
// credential must be the same on every request and on every replica: one that
// changed would give itself away. It is therefore derived from the address with
// a server secret.
//
// Changing that secret changes every made-up credential but no real one. Do not
// rotate it casually.

// newDecoyKey is the default until SetDecoySecret is called: fine for one
// process, not for several replicas.
func newDecoyKey() []byte {
	key := make([]byte, sha256.Size)
	if _, err := rand.Read(key); err != nil {
		panic("auth: cannot generate decoy key: " + err.Error())
	}
	return key
}

// SetDecoySecret derives the decoy key from a secret all replicas share.
func (a *AuthService) SetDecoySecret(secret string) {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("cloistr-vault passkey decoy v1"))
	a.decoyKey = mac.Sum(nil)
}

// derive maps an address to 32 stable bytes for one purpose. It takes the
// address exactly as the users lookup does: folding case here and not there
// would itself tell the two kinds of address apart.
func (a *AuthService) derive(purpose, email string) []byte {
	mac := hmac.New(sha256.New, a.decoyKey)
	mac.Write([]byte(purpose + "\x00" + email))
	return mac.Sum(nil)
}

// decoyIDLengths are the credential ID lengths common authenticators use.
var decoyIDLengths = []int{16, 20, 32, 32}

// decoyCredentials look like what this service hands out for real passkeys: the
// web registration records no transports, so there are none here either. One
// address in four gets two, as some people have; always one would mark every
// longer list as real. They have no public key, so nothing can verify against
// them.
func (a *AuthService) decoyCredentials(email string) []webauthn.Credential {
	shape := a.derive("shape", email)
	count := 1
	if shape[0]%4 == 0 {
		count = 2
	}
	creds := make([]webauthn.Credential, count)
	for i := range creds {
		length := decoyIDLengths[int(shape[i+1])%len(decoyIDLengths)]
		creds[i].ID = a.derive(fmt.Sprintf("credential %d", i), email)[:length]
	}
	return creds
}

// loginCandidate returns the account behind an address with its passkeys. An
// address without either gets a decoy, after the same queries; known says which.
func (a *AuthService) loginCandidate(email string) (user *WebAuthnUser, known bool, err error) {
	user = &WebAuthnUser{Email: email}
	err = a.db.QueryRow("SELECT id FROM users WHERE email = $1", email).Scan(&user.ID)
	if errors.Is(err, sql.ErrNoRows) {
		user.ID, err = uuid.FromBytes(a.derive("user", email)[:16])
	}
	if err != nil {
		return nil, false, fmt.Errorf("look up passkey user: %w", err)
	}

	user.Credentials, err = a.getWebAuthnCredentials(user.ID)
	if errors.Is(err, ErrNoCredentialsForUser) {
		user.Credentials = a.decoyCredentials(email)
		return user, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return user, true, nil
}

// storeLoginSession keeps the one sign-in challenge under way for an address,
// replacing an earlier one. It is keyed by the address, not the account,
// because there may be none.
func (a *AuthService) storeLoginSession(email string, session *webauthn.SessionData) error {
	data, err := encodeSession(session)
	if err != nil {
		return err
	}
	if err := a.pruneWebAuthnSessions(); err != nil {
		return err
	}
	_, err = a.db.Exec(`
		INSERT INTO webauthn_sessions (id, session_data, ceremony_type, challenge, expires_at)
		VALUES ($1, $2, 'authentication', $3, $4)
		ON CONFLICT (id) DO UPDATE SET
			session_data = EXCLUDED.session_data,
			challenge = EXCLUDED.challenge,
			expires_at = EXCLUDED.expires_at`,
		a.loginSessionID(email), data, session.Challenge, time.Now().Add(5*time.Minute))
	return err
}

// claimLoginSession deletes the address's challenge and returns it, so
// concurrent finishes cannot share it.
func (a *AuthService) claimLoginSession(email string) (*webauthn.SessionData, error) {
	return a.claimSession(`
		DELETE FROM webauthn_sessions
		WHERE id::text = $1 AND ceremony_type = 'authentication'
		RETURNING session_data, expires_at`, a.loginSessionID(email))
}

func (a *AuthService) loginSessionID(email string) string {
	return uuid.Must(uuid.FromBytes(a.derive("session", email)[:16])).String()
}
