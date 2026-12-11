package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/coldforge/vault/internal/models"
	"github.com/coldforge/vault/internal/observability"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/google/uuid"
)

// Changing how an account is signed in to or recovered takes more than a
// session: the user first proves one of the methods the account already has,
// and gets a short-lived, single-use proof to send with the change.

var (
	// ErrReauthRequired: no valid proof came with the request.
	ErrReauthRequired = errors.New("confirm it's you first")
	// ErrReauthFailed: the method offered did not check out.
	ErrReauthFailed = errors.New("could not confirm it's you")
	// ErrUnknownReauthAction: the confirmation did not name an action it is for.
	ErrUnknownReauthAction = errors.New("unknown action to confirm")
)

// The actions a proof can be for. A proof works only for the one it was
// issued for, so confirming one change cannot authorise another.
const (
	ActionAddPasskey         = "add_passkey"
	ActionRemovePasskey      = "remove_passkey"
	ActionRegenerateRecovery = "regenerate_recovery_codes"
	ActionDeleteAccount      = "delete_account"
)

func validReauthAction(action string) bool {
	switch action {
	case ActionAddPasskey, ActionRemovePasskey, ActionRegenerateRecovery, ActionDeleteAccount:
		return true
	}
	return false
}

const (
	reauthProofTTL = 5 * time.Minute

	purposeLogin       = "authentication"
	purposeReauth      = "reauth"
	purposeReauthProof = "reauth_proof"

	// ReauthEventTag must be on the Nostr event signed for a reauth. Nostr
	// clients sign kind 22242 for relays without asking; those events never
	// carry this tag, so one cannot be passed off as a confirmation.
	ReauthEventTag = "cloistr-vault-confirm"
)

// ReauthMethods lists the methods the account can prove: "email", "nostr",
// "passkey". Every account has email or nostr.
func (a *AuthService) ReauthMethods(userID uuid.UUID) ([]string, error) {
	methods := []string{}
	rows, err := a.db.Query(`SELECT DISTINCT type FROM auth_methods WHERE user_id = $1 ORDER BY type`, userID)
	if err != nil {
		return nil, fmt.Errorf("database error: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, fmt.Errorf("scan error: %w", err)
		}
		methods = append(methods, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("database error: %w", err)
	}
	if a.webauthn == nil {
		return methods, nil
	}
	var hasPasskey bool
	if err := a.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM webauthn_credentials WHERE user_id = $1)`, userID).Scan(&hasPasskey); err != nil {
		return nil, fmt.Errorf("database error: %w", err)
	}
	if hasPasskey {
		methods = append(methods, "passkey")
	}
	return methods, nil
}

// ReauthWithEmail proves the account's email sign-in with its auth key. It never
// takes the password: an account not yet upgraded to an auth key gets
// ErrAuthUpgradeRequired, and upgrades by signing in once.
func (a *AuthService) ReauthWithEmail(userID uuid.UUID, authKey *string, action string) (string, error) {
	if !validReauthAction(action) {
		return "", ErrUnknownReauthAction
	}
	if authKey == nil {
		return "", ErrReauthFailed
	}
	var email string
	err := a.db.QueryRow(`SELECT identifier FROM auth_methods WHERE user_id = $1 AND type = 'email'`, userID).Scan(&email)
	if err == sql.ErrNoRows {
		return "", ErrReauthFailed
	}
	if err != nil {
		return "", fmt.Errorf("database error: %w", err)
	}
	user, err := a.verifyEmailUser(&models.LoginRequest{Email: &email, AuthKey: authKey})
	if err != nil {
		if errors.Is(err, ErrInvalidCredentials) {
			return "", ErrReauthFailed
		}
		return "", err
	}
	if user.ID != userID {
		return "", ErrReauthFailed
	}
	return a.issueReauthProof(userID, "email", action)
}

// BeginReauthNostr issues a challenge for the account's own Nostr key.
func (a *AuthService) BeginReauthNostr(userID uuid.UUID) (*Challenge, error) {
	pubkey, err := a.nostrPubkeyOf(userID)
	if err != nil {
		return nil, err
	}
	return a.issueNostrChallenge(pubkey, purposeReauth, userID)
}

// ReauthWithNostr proves the account's Nostr key with a signed event.
func (a *AuthService) ReauthWithNostr(userID uuid.UUID, signedEventJSON, action string) (string, error) {
	if !validReauthAction(action) {
		return "", ErrUnknownReauthAction
	}
	pubkey, err := a.nostrPubkeyOf(userID)
	if err != nil {
		return "", err
	}
	if err := a.verifyNostrChallengeEvent(pubkey, signedEventJSON, purposeReauth, userID); err != nil {
		if isNostrRefusal(err) {
			observability.Warn("nostr reauth refused", "user_id", userID.String(), "error", err)
			return "", ErrReauthFailed
		}
		return "", err
	}
	return a.issueReauthProof(userID, "nostr", action)
}

func (a *AuthService) nostrPubkeyOf(userID uuid.UUID) (string, error) {
	var pubkey string
	err := a.db.QueryRow(`SELECT nostr_pubkey FROM auth_methods WHERE user_id = $1 AND type = 'nostr'`, userID).Scan(&pubkey)
	if err == sql.ErrNoRows {
		return "", ErrReauthFailed
	}
	if err != nil {
		return "", fmt.Errorf("database error: %w", err)
	}
	return pubkey, nil
}

// BeginReauthPasskey starts an assertion by one of the account's passkeys. Its
// ceremony type is its own, so a login assertion cannot answer it.
func (a *AuthService) BeginReauthPasskey(userID uuid.UUID) (*protocol.CredentialAssertion, error) {
	user, err := a.userWithPasskeys(userID)
	if err != nil {
		return nil, err
	}
	options, session, err := a.webauthn.BeginLogin(user)
	if err != nil {
		return nil, fmt.Errorf("failed to begin reauth: %w", err)
	}
	if err := a.storeWebAuthnSession(userID, session, purposeReauth); err != nil {
		return nil, fmt.Errorf("failed to store session: %w", err)
	}
	return options, nil
}

// ReauthWithPasskey proves one of the account's passkeys.
func (a *AuthService) ReauthWithPasskey(userID uuid.UUID, response *protocol.ParsedCredentialAssertionData, action string) (string, error) {
	if !validReauthAction(action) {
		return "", ErrUnknownReauthAction
	}
	user, err := a.userWithPasskeys(userID)
	if err != nil {
		return "", err
	}
	session, err := a.claimWebAuthnSession(userID, purposeReauth)
	if errors.Is(err, ErrSessionNotFound) || errors.Is(err, ErrSessionExpired) {
		return "", ErrReauthFailed
	}
	if err != nil {
		return "", err
	}
	credential, err := a.webauthn.ValidateLogin(user, *session, response)
	if err != nil {
		observability.Warn("passkey reauth refused", "user_id", userID.String(), "error", err)
		return "", ErrReauthFailed
	}
	if err := a.updateCredentialUsage(credential.ID, credential.Authenticator.SignCount); err != nil {
		observability.Warn("failed to update credential usage", "error", err)
	}
	return a.issueReauthProof(userID, "passkey", action)
}

func (a *AuthService) userWithPasskeys(userID uuid.UUID) (*WebAuthnUser, error) {
	if a.webauthn == nil {
		return nil, ErrWebAuthnNotConfigured
	}
	credentials, err := a.getWebAuthnCredentials(userID)
	if errors.Is(err, ErrNoCredentialsForUser) {
		return nil, ErrReauthFailed
	}
	if err != nil {
		return nil, err
	}
	user, err := a.getUserForWebAuthn(userID)
	if err != nil {
		return nil, err
	}
	user.Credentials = credentials
	return user, nil
}

// issueReauthProof returns a proof for userID and action. Only its hash is
// stored, in the challenge table both replicas share.
func (a *AuthService) issueReauthProof(userID uuid.UUID, method, action string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("failed to generate proof: %w", err)
	}
	proof := hex.EncodeToString(b)
	err := a.challenges.Put(context.Background(), Challenge{
		ID:        uuid.NewString(),
		Value:     hashReauthProof(proof),
		UserID:    userID,
		ExpiresAt: time.Now().Add(reauthProofTTL),
		Metadata:  map[string]interface{}{"purpose": purposeReauthProof, "action": action},
	})
	if err != nil {
		return "", err
	}
	observability.Info("user confirmed identity", "user_id", userID.String(), "method", method, "action", action)
	return proof, nil
}

func hashReauthProof(proof string) string {
	sum := sha256.Sum256([]byte(proof))
	return "proof:" + hex.EncodeToString(sum[:])
}

// CheckReauthProof reports whether proof is live, belongs to userID and was
// issued for action, without spending it. Returns ErrReauthRequired when not.
func (a *AuthService) CheckReauthProof(userID uuid.UUID, proof, action string) error {
	_, err := a.findReauthProof(userID, proof, action)
	return err
}

// SpendReauthProof is CheckReauthProof, then uses the proof up: of concurrent
// requests with one proof, exactly one succeeds.
func (a *AuthService) SpendReauthProof(userID uuid.UUID, proof, action string) error {
	ch, err := a.findReauthProof(userID, proof, action)
	if err != nil {
		return err
	}
	spent, err := a.challenges.Consume(context.Background(), ch.ID)
	if err != nil {
		return err
	}
	if !spent {
		return ErrReauthRequired
	}
	return nil
}

func (a *AuthService) findReauthProof(userID uuid.UUID, proof, action string) (*Challenge, error) {
	if proof == "" {
		return nil, ErrReauthRequired
	}
	ch, err := a.challenges.Lookup(context.Background(), hashReauthProof(proof))
	if err != nil {
		return nil, err
	}
	if ch == nil || ch.Metadata["purpose"] != purposeReauthProof || ch.Metadata["action"] != action || ch.UserID != userID || time.Now().After(ch.ExpiresAt) {
		return nil, ErrReauthRequired
	}
	return ch, nil
}
