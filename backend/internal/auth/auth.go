package auth

import (
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-common/relayprefs"
	"github.com/coldforge/vault/internal/crypto"
	"github.com/coldforge/vault/internal/identity"
	"github.com/coldforge/vault/internal/models"
	"github.com/coldforge/vault/internal/observability"
	"github.com/coldforge/vault/internal/recovery"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrUserNotFound      = errors.New("user not found")
	ErrUserExists        = errors.New("user already exists")
	// ErrAuthUpgradeRequired: a v1 account was sent only an auth key. Its
	// verifier is over the password, so the client must sign in once with
	// both to swap it.
	ErrAuthUpgradeRequired = errors.New("auth upgrade required")
	// ErrInvalidAuthKey: the auth key is not 64 hex characters.
	ErrInvalidAuthKey = errors.New("auth key must be 64 hex characters")
	// ErrPasswordNotAccepted: registration sent the master password.
	ErrPasswordNotAccepted = errors.New("the master password must not be sent; send auth_key")
	ErrInvalidAuthMethod = errors.New("invalid authentication method")
	ErrChallengeExpired  = errors.New("challenge expired")
	ErrInvalidChallenge  = errors.New("invalid challenge")
	ErrLightningDisabled = errors.New("lightning login is disabled")
	// ErrKeyProofRequired: a Nostr registration without a valid signed challenge.
	ErrKeyProofRequired = errors.New("registration needs a challenge signed by this key")
	// ErrClientOutdated: the signed event does not say which site it is for, as
	// pages loaded before that was required do not.
	ErrClientOutdated = errors.New("signed event does not name a site")
)

type AuthService struct {
	db              *sql.DB
	recoveryService *recovery.Service
	webauthn        *webauthn.WebAuthn
	relayPrefs      *relayprefs.Client
	challenges      ChallengeStore
	origin          string // see SetOrigin
	decoyKey        []byte // see SetDecoySecret
}

type Challenge struct {
	ID        string                 `json:"id"`
	Value     string                 `json:"value"`
	UserID    uuid.UUID             `json:"user_id,omitempty"`
	ExpiresAt time.Time             `json:"expires_at"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
}

func NewAuthService(db *sql.DB, relayPrefsClient *relayprefs.Client) *AuthService {
	return &AuthService{
		db:              db,
		recoveryService: recovery.NewService(db),
		relayPrefs:      relayPrefsClient,
		challenges:      newPGChallengeStore(db),
		decoyKey:        newDecoyKey(),
	}
}

// SetOrigin sets the site address (scheme://host[:port]) that signed Nostr
// events must name. Until it is set, every one of them is refused.
func (a *AuthService) SetOrigin(origin string) {
	a.origin = origin
}

// GetRecoveryService returns the recovery service for external use
func (a *AuthService) GetRecoveryService() *recovery.Service {
	return a.recoveryService
}

// RegisterUser creates a new user account and returns recovery codes
func (a *AuthService) RegisterUser(req *models.RegisterRequest) (*models.RegisterResponse, error) {
	switch req.Method {
	case "email":
		return a.registerEmailUser(req)
	case "nostr":
		return a.registerNostrUser(req)
	default:
		return nil, ErrInvalidAuthMethod
	}
}

// LoginUser authenticates a user and returns a session
func (a *AuthService) LoginUser(req *models.LoginRequest) (*models.AuthResponse, error) {
	switch req.Method {
	case "email":
		return a.loginEmailUser(req)
	case "nostr":
		return nil, fmt.Errorf("nostr login uses AuthenticateWithNostr, not LoginUser")
	default:
		return nil, ErrInvalidAuthMethod
	}
}

// registerEmailUser handles email/password registration
func (a *AuthService) registerEmailUser(req *models.RegisterRequest) (*models.RegisterResponse, error) {
	if req.Password != nil {
		return nil, ErrPasswordNotAccepted
	}
	if req.Email == nil || req.AuthKey == nil {
		return nil, errors.New("email and auth_key are required")
	}
	email := normalizeEmail(*req.Email)
	req.Email = &email
	authKey, err := parseAuthKey(*req.AuthKey)
	if err != nil {
		return nil, err
	}

	// Check if user already exists
	var exists bool
	err = a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM users u JOIN auth_methods am ON u.id = am.user_id WHERE am.identifier = $1 AND am.type = 'email')", *req.Email).Scan(&exists)
	if err != nil {
		return nil, fmt.Errorf("database error: %w", err)
	}
	if exists {
		return nil, ErrUserExists
	}

	// Start transaction
	tx, err := a.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("failed to start transaction: %w", err)
	}
	defer tx.Rollback()

	// Create user
	userID := uuid.New()
	now := time.Now()

	_, err = tx.Exec("INSERT INTO users (id, email, created_at, updated_at) VALUES ($1, $2, $3, $4)",
		userID, *req.Email, now, now)
	if err != nil {
		return nil, fmt.Errorf("failed to create user: %w", err)
	}

	// Generate salt and hash the auth key (never the password)
	salt, err := crypto.GenerateSalt()
	if err != nil {
		return nil, fmt.Errorf("failed to generate salt: %w", err)
	}

	verifier, err := crypto.HashPassword(authKey, salt)
	if err != nil {
		return nil, fmt.Errorf("failed to hash auth key: %w", err)
	}

	// Create auth method
	authMethodID := uuid.New()
	_, err = tx.Exec("INSERT INTO auth_methods (id, user_id, type, identifier, salt, password_hash, auth_version, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, 2, $7, $8)",
		authMethodID, userID, "email", *req.Email, salt, verifier, now, now)
	if err != nil {
		return nil, fmt.Errorf("failed to create auth method: %w", err)
	}

	// Create initial vault with provided data
	err = a.createInitialVault(tx, userID, req.VaultData)
	if err != nil {
		return nil, fmt.Errorf("failed to create initial vault: %w", err)
	}

	// Generate recovery codes
	recoveryCodes, err := a.recoveryService.GenerateCodes(tx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to generate recovery codes: %w", err)
	}

	// Commit transaction
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit transaction: %w", err)
	}

	user := models.User{
		ID:        userID,
		Email:     *req.Email,
		CreatedAt: now,
		UpdatedAt: now,
	}

	// Create session for the new user
	authResp, err := a.createSession(user)
	if err != nil {
		return nil, fmt.Errorf("failed to create session: %w", err)
	}

	observability.Info("user registered",
		"user_id", userID.String(),
		"method", "email",
	)

	return &models.RegisterResponse{
		Token:         authResp.Token,
		User:          user,
		ExpiresAt:     authResp.ExpiresAt,
		RecoveryCodes: recoveryCodes.Codes,
		Warning:       recoveryCodes.Warning,
	}, nil
}

// registerNostrUser handles Nostr keypair registration
func (a *AuthService) registerNostrUser(req *models.RegisterRequest) (*models.RegisterResponse, error) {
	if req.NostrPubkey == nil {
		return nil, errors.New("nostr public key is required")
	}

	// Validate Nostr public key format
	_, err := crypto.NostrPublicKeyFromHex(*req.NostrPubkey)
	if err != nil {
		return nil, fmt.Errorf("invalid nostr public key: %w", err)
	}

	// A public key is public: the account goes only to whoever can sign with it.
	if req.SignedEvent == nil {
		return nil, ErrKeyProofRequired
	}
	if err := a.verifyNostrChallengeEvent(*req.NostrPubkey, *req.SignedEvent, purposeLogin, uuid.Nil); err != nil {
		if isNostrRefusal(err) {
			return nil, ErrKeyProofRequired
		}
		return nil, err
	}

	// Check if user already exists
	var exists bool
	err = a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM users u JOIN auth_methods am ON u.id = am.user_id WHERE am.nostr_pubkey = $1 AND am.type = 'nostr')", *req.NostrPubkey).Scan(&exists)
	if err != nil {
		return nil, fmt.Errorf("database error: %w", err)
	}
	if exists {
		return nil, ErrUserExists
	}

	// Start transaction
	tx, err := a.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("failed to start transaction: %w", err)
	}
	defer tx.Rollback()

	// Create user
	userID := uuid.New()
	now := time.Now()
	email := fmt.Sprintf("%s@nostr.local", (*req.NostrPubkey)[:16]) // Pseudo email for compatibility

	_, err = tx.Exec("INSERT INTO users (id, email, created_at, updated_at) VALUES ($1, $2, $3, $4)",
		userID, email, now, now)
	if err != nil {
		return nil, fmt.Errorf("failed to create user: %w", err)
	}

	// Create auth method
	authMethodID := uuid.New()
	_, err = tx.Exec("INSERT INTO auth_methods (id, user_id, type, identifier, nostr_pubkey, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, $7)",
		authMethodID, userID, "nostr", *req.NostrPubkey, *req.NostrPubkey, now, now)
	if err != nil {
		return nil, fmt.Errorf("failed to create auth method: %w", err)
	}

	// Create initial vault
	err = a.createInitialVault(tx, userID, req.VaultData)
	if err != nil {
		return nil, fmt.Errorf("failed to create initial vault: %w", err)
	}

	// Generate recovery codes
	recoveryCodes, err := a.recoveryService.GenerateCodes(tx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to generate recovery codes: %w", err)
	}

	// Commit transaction
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit transaction: %w", err)
	}

	user := models.User{
		ID:          userID,
		Email:       email,
		CreatedAt:   now,
		UpdatedAt:   now,
		AuthMethod:  "nostr",
		NostrPubkey: *req.NostrPubkey,
		DisplayName: identity.FormatNpubShort(*req.NostrPubkey),
	}

	// Create session for the new user
	authResp, err := a.createSession(user)
	if err != nil {
		return nil, fmt.Errorf("failed to create session: %w", err)
	}

	observability.Info("user registered",
		"user_id", userID.String(),
		"method", "nostr",
	)

	return &models.RegisterResponse{
		Token:         authResp.Token,
		User:          user,
		ExpiresAt:     authResp.ExpiresAt,
		RecoveryCodes: recoveryCodes.Codes,
		Warning:       recoveryCodes.Warning,
	}, nil
}

// parseAuthKey checks and canonicalises a client-derived auth key: 32 bytes
// as 64 hex characters, lower-cased so any client's spelling verifies.
func parseAuthKey(s string) (string, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		return "", ErrInvalidAuthKey
	}
	return hex.EncodeToString(b), nil
}

// dummySalt lets a failed lookup run the same slow verifier as a real one, so
// response time does not reveal whether an email has an account. Random per
// process so nothing about it can be precomputed.
var dummySalt = func() []byte {
	s, err := crypto.GenerateSalt()
	if err != nil {
		panic("auth: cannot generate dummy salt: " + err.Error())
	}
	return s
}()

// normalizeEmail is the form an email account is stored and looked up under.
// It matches the client's normalizeEmail, which salts the auth key, so an
// account is found and its key derived from the same string whatever case
// the user types.
func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func burnVerify(input string) {
	_ = crypto.VerifyPassword(input, dummySalt, nil)
}

// loginEmailUser signs in an email account.
func (a *AuthService) loginEmailUser(req *models.LoginRequest) (*models.AuthResponse, error) {
	user, err := a.verifyEmailUser(req)
	if err != nil {
		return nil, err
	}
	return a.createSession(*user)
}

// verifyEmailUser checks an email account's sign-in secret.
//
// Unknown email, wrong key and wrong password all return ErrInvalidCredentials
// after the same scrypt work. A v2 account takes only the auth key. A v1
// account takes the password (old clients, and the one upgrade sign-in); when
// the auth key comes with it, the verifier is swapped and the account is v2
// from then on. A v1 account sent only the auth key gets
// ErrAuthUpgradeRequired, which does reveal that a not-yet-upgraded account
// exists; that set only shrinks.
func (a *AuthService) verifyEmailUser(req *models.LoginRequest) (*models.User, error) {
	if req.Email == nil || (req.AuthKey == nil && req.Password == nil) {
		return nil, errors.New("email and auth_key are required")
	}
	email := normalizeEmail(*req.Email)
	req.Email = &email
	var authKey string
	if req.AuthKey != nil {
		k, err := parseAuthKey(*req.AuthKey)
		if err != nil {
			return nil, err
		}
		authKey = k
	}
	// What a failed lookup burns time on: anything of the shape a real
	// attempt would have verified.
	attempt := authKey
	if attempt == "" {
		attempt = *req.Password
	}

	var user models.User
	var authMethod models.AuthMethod
	var authMethodID uuid.UUID
	var version int

	query := `
		SELECT u.id, u.email, u.created_at, u.updated_at,
		       am.id, am.salt, am.password_hash, am.auth_version
		FROM users u
		JOIN auth_methods am ON u.id = am.user_id
		WHERE am.identifier = $1 AND am.type = 'email'
	`

	err := a.db.QueryRow(query, *req.Email).Scan(
		&user.ID, &user.Email, &user.CreatedAt, &user.UpdatedAt,
		&authMethodID, &authMethod.Salt, &authMethod.PasswordHash, &version)
	if err != nil {
		if err == sql.ErrNoRows {
			burnVerify(attempt)
			return nil, ErrInvalidCredentials
		}
		return nil, fmt.Errorf("database error: %w", err)
	}

	if version >= 2 {
		// Never accept the password here: a server that could ask for it
		// would be back to seeing it.
		if authKey == "" {
			burnVerify(attempt)
			return nil, ErrInvalidCredentials
		}
		if !crypto.VerifyPassword(authKey, authMethod.Salt, authMethod.PasswordHash) {
			return nil, ErrInvalidCredentials
		}
		return &user, nil
	}

	if req.Password == nil {
		// Same scrypt work as every other answer, so the 409 is not also
		// detectable by its speed.
		burnVerify(attempt)
		return nil, ErrAuthUpgradeRequired
	}
	if !crypto.VerifyPassword(*req.Password, authMethod.Salt, authMethod.PasswordHash) {
		return nil, ErrInvalidCredentials
	}
	if authKey != "" {
		if err := a.upgradeToAuthKey(authMethodID, authKey); err != nil {
			return nil, err
		}
		observability.Info("email account upgraded to auth key", "user_id", user.ID.String())
	}
	return &user, nil
}

// upgradeToAuthKey replaces a v1 password verifier with an auth-key verifier.
// The WHERE on auth_version makes a concurrent second upgrade a no-op.
func (a *AuthService) upgradeToAuthKey(authMethodID uuid.UUID, authKey string) error {
	salt, err := crypto.GenerateSalt()
	if err != nil {
		return fmt.Errorf("failed to generate salt: %w", err)
	}
	verifier, err := crypto.HashPassword(authKey, salt)
	if err != nil {
		return fmt.Errorf("failed to hash auth key: %w", err)
	}
	if _, err := a.db.Exec(`
		UPDATE auth_methods
		SET salt = $1, password_hash = $2, auth_version = 2, updated_at = NOW()
		WHERE id = $3 AND auth_version = 1`,
		salt, verifier, authMethodID); err != nil {
		return fmt.Errorf("failed to upgrade auth method: %w", err)
	}
	return nil
}

// createSession creates a new session for the user
func (a *AuthService) createSession(user models.User) (*models.AuthResponse, error) {
	sessionID := uuid.New()
	token := uuid.New().String() // In production, use proper JWT
	expiresAt := time.Now().Add(24 * time.Hour)
	now := time.Now()
	
	// Store session in database
	_, err := a.db.Exec("INSERT INTO sessions (id, user_id, token, expires_at, created_at) VALUES ($1, $2, $3, $4, $5)",
		sessionID, user.ID, token, expiresAt, now)
	if err != nil {
		return nil, fmt.Errorf("failed to create session: %w", err)
	}
	
	return &models.AuthResponse{
		Token:     token,
		User:      user,
		ExpiresAt: expiresAt,
	}, nil
}

// ValidateSession validates a session token
func (a *AuthService) ValidateSession(token string) (*models.User, error) {
	var user models.User
	var expiresAt time.Time
	var nostrPubkey sql.NullString
	var authMethodType sql.NullString

	query := `
		SELECT u.id, u.email, u.created_at, u.updated_at, s.expires_at, am.type, am.nostr_pubkey
		FROM users u
		JOIN sessions s ON u.id = s.user_id
		LEFT JOIN auth_methods am ON u.id = am.user_id
		WHERE s.token = $1
		LIMIT 1
	`

	err := a.db.QueryRow(query, token).Scan(
		&user.ID, &user.Email, &user.CreatedAt, &user.UpdatedAt, &expiresAt,
		&authMethodType, &nostrPubkey)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrInvalidCredentials
		}
		return nil, fmt.Errorf("database error: %w", err)
	}

	// Check if session is expired
	if time.Now().After(expiresAt) {
		// Clean up expired session
		if _, err := a.db.Exec("DELETE FROM sessions WHERE token = $1", token); err != nil {
			observability.Warn("failed to delete expired session", "error", err)
		}
		return nil, ErrInvalidCredentials
	}

	// Populate extended user fields
	if authMethodType.Valid {
		user.AuthMethod = authMethodType.String
	}

	if nostrPubkey.Valid && nostrPubkey.String != "" {
		user.NostrPubkey = nostrPubkey.String
		user.DisplayName = identity.FormatNpubShort(nostrPubkey.String)
	} else if user.AuthMethod == "" || user.AuthMethod == "email" {
		user.AuthMethod = "email"
		user.DisplayName = user.Email
	}

	return &user, nil
}

// FindOrProvisionByNostrPubkey looks up an existing vault user by Nostr pubkey
// (via the auth_methods table) and returns it. If no matching user exists, a new
// user row and a 'nostr' auth_method row are INSERT-ed (additive only — no
// existing rows are touched). The returned user is suitable for setting in the
// Gin context just like a session-validated user.
func (a *AuthService) FindOrProvisionByNostrPubkey(pubkey string) (*models.User, error) {
	user, err := a.findOrProvision(pubkey)
	// A new account's first page load sends several requests at once. One of
	// them creates the account; for the others it exists by now.
	var dup *pq.Error
	if errors.As(err, &dup) && dup.Code == "23505" { // unique_violation
		return a.findOrProvision(pubkey)
	}
	return user, err
}

func (a *AuthService) findOrProvision(pubkey string) (*models.User, error) {
	// --- 1. Look up existing user ---
	var user models.User
	query := `
		SELECT u.id, u.email, u.created_at, u.updated_at
		FROM users u
		JOIN auth_methods am ON u.id = am.user_id
		WHERE am.nostr_pubkey = $1 AND am.type = 'nostr'
		LIMIT 1
	`
	err := a.db.QueryRow(query, pubkey).Scan(
		&user.ID, &user.Email, &user.CreatedAt, &user.UpdatedAt)
	if err == nil {
		user.AuthMethod = "nostr"
		user.NostrPubkey = pubkey
		user.DisplayName = identity.FormatNpubShort(pubkey)
		return &user, nil
	}
	if err != sql.ErrNoRows {
		return nil, fmt.Errorf("db lookup by nostr pubkey: %w", err)
	}

	// --- 2. Provision a new user (additive, no migration of existing rows) ---
	tx, err := a.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin provision transaction: %w", err)
	}
	defer tx.Rollback()

	userID := uuid.New()
	now := time.Now()
	// Pseudo-email keeps the NOT NULL constraint on users.email happy.
	pseudoEmail := fmt.Sprintf("%s@signer.cloistr.xyz", pubkey[:16])

	_, err = tx.Exec(
		"INSERT INTO users (id, email, created_at, updated_at) VALUES ($1, $2, $3, $4)",
		userID, pseudoEmail, now, now)
	if err != nil {
		return nil, fmt.Errorf("insert signer-provisioned user: %w", err)
	}

	authMethodID := uuid.New()
	_, err = tx.Exec(
		"INSERT INTO auth_methods (id, user_id, type, identifier, nostr_pubkey, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, $7)",
		authMethodID, userID, "nostr", pubkey, pubkey, now, now)
	if err != nil {
		return nil, fmt.Errorf("insert signer-provisioned auth_method: %w", err)
	}

	// Provision an empty vault so the user record is coherent.
	vaultID := uuid.New()
	_, err = tx.Exec(`
		INSERT INTO vaults (id, user_id, encrypted_data, encryption_salt, encryption_nonce, version, last_modified, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		vaultID, userID, []byte{}, []byte{}, []byte{}, 1, now, now)
	if err != nil {
		return nil, fmt.Errorf("insert signer-provisioned vault: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit signer provisioning: %w", err)
	}

	observability.Info("signer-provisioned vault user",
		"user_id", userID.String(),
		"pubkey_prefix", observability.ShortKey(pubkey),
	)

	user = models.User{
		ID:          userID,
		Email:       pseudoEmail,
		CreatedAt:   now,
		UpdatedAt:   now,
		AuthMethod:  "nostr",
		NostrPubkey: pubkey,
		DisplayName: identity.FormatNpubShort(pubkey),
	}
	return &user, nil
}

// RevokeSession revokes a session token
func (a *AuthService) RevokeSession(token string) error {
	_, err := a.db.Exec("DELETE FROM sessions WHERE token = $1", token)
	if err != nil {
		return fmt.Errorf("failed to revoke session: %w", err)
	}
	return nil
}

// createInitialVault creates the initial encrypted vault for a new user
func (a *AuthService) createInitialVault(tx *sql.Tx, userID uuid.UUID, encryptedData []byte) error {
	vaultID := uuid.New()
	now := time.Now()

	// For initial vault, we assume the client has already encrypted the data
	// In a real implementation, you might want additional validation

	_, err := tx.Exec(`
		INSERT INTO vaults (id, user_id, encrypted_data, encryption_salt, encryption_nonce, version, last_modified, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		vaultID, userID, encryptedData, []byte{}, []byte{}, 1, now, now)

	if err != nil {
		return fmt.Errorf("failed to create vault: %w", err)
	}

	return nil
}

// RecoverAccount recovers an account using a recovery code
// This resets the password and updates the vault with new encrypted data
func (a *AuthService) RecoverAccount(req *models.RecoveryRequest) (*models.AuthResponse, error) {
	req.Email = normalizeEmail(req.Email)
	// Get user by email
	var user models.User
	var userID uuid.UUID

	err := a.db.QueryRow(`
		SELECT u.id, u.email, u.created_at, u.updated_at
		FROM users u
		JOIN auth_methods am ON u.id = am.user_id
		WHERE am.identifier = $1 AND am.type = 'email'`,
		req.Email).Scan(&user.ID, &user.Email, &user.CreatedAt, &user.UpdatedAt)

	if err != nil {
		if err == sql.ErrNoRows {
			observability.Warn("recovery attempt for unknown email")
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("database error: %w", err)
	}
	userID = user.ID

	// Validate and consume the recovery code
	_, err = a.recoveryService.ConsumeCode(userID, req.RecoveryCode)
	if err != nil {
		observability.Warn("invalid recovery code",
			"user_id", userID.String(),
			"error", err.Error(),
		)
		return nil, fmt.Errorf("invalid recovery code: %w", err)
	}

	// Start transaction for password reset and vault update
	tx, err := a.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("failed to start transaction: %w", err)
	}
	defer tx.Rollback()

	// The new sign-in secret is the auth key derived from the new master
	// password; the password itself is never sent.
	newAuthKey, err := parseAuthKey(req.NewAuthKey)
	if err != nil {
		return nil, err
	}
	salt, err := crypto.GenerateSalt()
	if err != nil {
		return nil, fmt.Errorf("failed to generate salt: %w", err)
	}

	verifier, err := crypto.HashPassword(newAuthKey, salt)
	if err != nil {
		return nil, fmt.Errorf("failed to hash auth key: %w", err)
	}

	_, err = tx.Exec(`
		UPDATE auth_methods
		SET salt = $1, password_hash = $2, auth_version = 2, updated_at = $3
		WHERE user_id = $4 AND type = 'email'`,
		salt, verifier, time.Now(), userID)
	if err != nil {
		return nil, fmt.Errorf("failed to update password: %w", err)
	}

	// Update the vault with new encrypted data
	// The client re-encrypts the vault with the new password-derived key
	now := time.Now()
	_, err = tx.Exec(`
		UPDATE vaults
		SET encrypted_data = $1, version = version + 1, last_modified = $2
		WHERE user_id = $3`,
		req.VaultData, now, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to update vault: %w", err)
	}

	// Revoke all existing sessions for security
	_, err = tx.Exec("DELETE FROM sessions WHERE user_id = $1", userID)
	if err != nil {
		return nil, fmt.Errorf("failed to revoke sessions: %w", err)
	}

	// Commit transaction
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit: %w", err)
	}

	observability.Info("account recovered",
		"user_id", userID.String(),
	)

	// Create new session
	return a.createSession(user)
}