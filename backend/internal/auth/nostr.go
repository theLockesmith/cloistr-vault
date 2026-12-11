package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/coldforge/vault/internal/crypto"
	"github.com/coldforge/vault/internal/identity"
	"github.com/coldforge/vault/internal/models"
	"github.com/google/uuid"
)

// GenerateNostrChallengePublic generates a challenge for any Nostr pubkey
func (a *AuthService) GenerateNostrChallengePublic(pubkey string) (*Challenge, error) {
	return a.issueNostrChallenge(pubkey, purposeLogin, uuid.Nil)
}

// issueNostrChallenge issues a challenge good only for purpose, and only for
// userID when that is set.
func (a *AuthService) issueNostrChallenge(pubkey, purpose string, userID uuid.UUID) (*Challenge, error) {
	if len(pubkey) != 64 {
		return nil, fmt.Errorf("invalid pubkey format: expected 64 hex characters")
	}

	if _, err := hex.DecodeString(pubkey); err != nil {
		return nil, fmt.Errorf("invalid pubkey hex: %w", err)
	}

	challengeBytes := make([]byte, 32)
	if _, err := rand.Read(challengeBytes); err != nil {
		return nil, fmt.Errorf("failed to generate challenge: %w", err)
	}

	challengeHex := hex.EncodeToString(challengeBytes)

	challenge := &Challenge{
		ID:        uuid.New().String(),
		Value:     challengeHex,
		UserID:    userID,
		ExpiresAt: time.Now().Add(10 * time.Minute),
		Metadata: map[string]interface{}{
			"pubkey":    pubkey,
			"auth_type": "nostr",
			"issued_at": time.Now().Unix(),
			"purpose":   purpose,
		},
	}

	if err := a.challenges.Put(context.Background(), *challenge); err != nil {
		return nil, err
	}

	log.Printf("Generated Nostr challenge for pubkey: %s", pubkey[:16]+"...")
	return challenge, nil
}

// OriginEventTag names the site a signed event is for. Nostr clients sign kind
// 22242 for any relay that asks, over whatever challenge the relay sends, so the
// challenge alone does not show the user meant to sign in here.
const OriginEventTag = "cloistr-vault-origin"

// checkEventOrigin requires exactly one origin tag, holding exactly this
// server's configured origin, and no relay tag.
func (a *AuthService) checkEventOrigin(event *crypto.NostrEvent) error {
	var origins [][]string
	for _, tag := range event.Tags {
		if len(tag) == 0 {
			continue
		}
		switch tag[0] {
		case "relay":
			return ErrInvalidCredentials
		case OriginEventTag:
			origins = append(origins, tag)
		}
	}
	if len(origins) == 0 {
		return ErrClientOutdated
	}
	if a.origin == "" || len(origins) != 1 || len(origins[0]) != 2 || origins[0][1] != a.origin {
		return ErrInvalidCredentials
	}
	return nil
}

// verifyNostrChallengeEvent checks that signedEventJSON is a NIP-42 style event
// by pubkey, for this site, over a live challenge issued for purpose and
// userID, and uses the challenge up.
func (a *AuthService) verifyNostrChallengeEvent(pubkey, signedEventJSON, purpose string, userID uuid.UUID) error {
	var event crypto.NostrEvent
	if err := json.Unmarshal([]byte(signedEventJSON), &event); err != nil {
		return fmt.Errorf("%w: invalid signed event: %v", ErrInvalidCredentials, err)
	}

	if event.Kind != 22242 {
		return fmt.Errorf("%w: invalid event kind: expected 22242, got %d", ErrInvalidCredentials, event.Kind)
	}

	if event.PubKey != pubkey {
		return ErrInvalidCredentials
	}

	if err := a.checkEventOrigin(&event); err != nil {
		return err
	}

	challengeValue := event.TagValue("challenge")
	if challengeValue == "" {
		return ErrInvalidChallenge
	}

	ctx := context.Background()
	storedChallenge, err := a.challenges.Lookup(ctx, challengeValue)
	if err != nil {
		return err
	}
	if storedChallenge == nil {
		return ErrInvalidChallenge
	}

	if time.Now().After(storedChallenge.ExpiresAt) {
		if _, err := a.challenges.Consume(ctx, storedChallenge.ID); err != nil {
			log.Printf("failed to drop expired challenge: %v", err)
		}
		return ErrChallengeExpired
	}

	storedPubkey, ok := storedChallenge.Metadata["pubkey"].(string)
	if !ok || storedPubkey != pubkey {
		return ErrInvalidChallenge
	}

	if storedChallenge.Metadata["purpose"] != purpose || storedChallenge.UserID != userID {
		return ErrInvalidChallenge
	}
	if purpose == purposeReauth && event.TagValue(ReauthEventTag) == "" {
		return ErrInvalidChallenge
	}

	// NIP-42: created_at within ±5 minutes
	eventTime := time.Unix(event.CreatedAt, 0)
	diff := time.Since(eventTime)
	if diff < -5*time.Minute || diff > 5*time.Minute {
		return ErrInvalidCredentials
	}

	if err := crypto.VerifyNostrEventSignature(&event); err != nil {
		return ErrInvalidCredentials
	}

	// All checks passed — consume the challenge. Only the request whose
	// delete actually removes the row is admitted (single-use across replicas).
	consumed, err := a.challenges.Consume(ctx, storedChallenge.ID)
	if err != nil {
		return err
	}
	if !consumed {
		return ErrInvalidChallenge
	}
	return nil
}

// isNostrRefusal separates "this event proves nothing" from a server fault.
func isNostrRefusal(err error) bool {
	return errors.Is(err, ErrInvalidCredentials) || errors.Is(err, ErrInvalidChallenge) || errors.Is(err, ErrChallengeExpired)
}

// AuthenticateWithNostr verifies a NIP-42 style signed event and authenticates the user.
func (a *AuthService) AuthenticateWithNostr(pubkey, signedEventJSON string) (*models.User, string, error) {
	if pubkey == "" || signedEventJSON == "" {
		return nil, "", fmt.Errorf("pubkey and signed_event are required")
	}

	if err := a.verifyNostrChallengeEvent(pubkey, signedEventJSON, purposeLogin, uuid.Nil); err != nil {
		return nil, "", err
	}

	log.Printf("Nostr authentication verified for pubkey: %s", pubkey[:16]+"...")

	// Check if user exists with this pubkey
	var user models.User
	err := a.db.QueryRow(`
		SELECT u.id, u.email, u.created_at, u.updated_at
		FROM users u
		JOIN auth_methods am ON u.id = am.user_id
		WHERE am.nostr_pubkey = $1 AND am.type = 'nostr'`,
		pubkey).Scan(&user.ID, &user.Email, &user.CreatedAt, &user.UpdatedAt)

	if err != nil {
		if err == sql.ErrNoRows {
			return a.createNostrUser(pubkey)
		}
		return nil, "", fmt.Errorf("database error: %w", err)
	}

	user.AuthMethod = "nostr"
	user.NostrPubkey = pubkey
	user.DisplayName = identity.FormatNpubShort(pubkey)

	token := uuid.New().String()
	expiresAt := time.Now().Add(24 * time.Hour)

	_, err = a.db.Exec("INSERT INTO sessions (id, user_id, token, expires_at, created_at) VALUES ($1, $2, $3, $4, $5)",
		uuid.New(), user.ID, token, expiresAt, time.Now())
	if err != nil {
		return nil, "", fmt.Errorf("failed to create session: %w", err)
	}

	log.Printf("Nostr authentication successful for user: %s", user.ID.String())
	return &user, token, nil
}

// createNostrUser auto-creates a user account from Nostr public key
func (a *AuthService) createNostrUser(pubkey string) (*models.User, string, error) {
	log.Printf("Auto-creating user from Nostr pubkey: %s", pubkey[:16]+"...")

	tx, err := a.db.Begin()
	if err != nil {
		return nil, "", fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	userID := uuid.New()
	now := time.Now()
	email := fmt.Sprintf("%s@nostr.local", pubkey[:16])

	_, err = tx.Exec("INSERT INTO users (id, email, created_at, updated_at) VALUES ($1, $2, $3, $4)",
		userID, email, now, now)
	if err != nil {
		return nil, "", fmt.Errorf("failed to create user: %w", err)
	}

	authMethodID := uuid.New()
	_, err = tx.Exec("INSERT INTO auth_methods (id, user_id, type, identifier, nostr_pubkey, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, $7)",
		authMethodID, userID, "nostr", pubkey, pubkey, now, now)
	if err != nil {
		return nil, "", fmt.Errorf("failed to create auth method: %w", err)
	}

	// Empty, as for an account made through the Cloistr signer: the client
	// creates the encrypted vault on first unlock.
	err = a.createInitialVault(tx, userID, []byte{})
	if err != nil {
		return nil, "", fmt.Errorf("failed to create initial vault: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, "", fmt.Errorf("failed to commit transaction: %w", err)
	}

	token := uuid.New().String()
	expiresAt := time.Now().Add(24 * time.Hour)

	_, err = a.db.Exec("INSERT INTO sessions (id, user_id, token, expires_at, created_at) VALUES ($1, $2, $3, $4, $5)",
		uuid.New(), userID, token, expiresAt, time.Now())
	if err != nil {
		return nil, "", fmt.Errorf("failed to create session: %w", err)
	}

	user := &models.User{
		ID:          userID,
		Email:       email,
		CreatedAt:   now,
		UpdatedAt:   now,
		AuthMethod:  "nostr",
		NostrPubkey: pubkey,
		DisplayName: identity.FormatNpubShort(pubkey),
	}

	log.Printf("Auto-created Nostr user: %s with display name: %s", userID.String(), user.DisplayName)
	return user, token, nil
}
