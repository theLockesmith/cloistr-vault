package api

import (
	stderrors "errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-common/errors"
	"github.com/coldforge/vault/internal/auth"
	"github.com/coldforge/vault/internal/crypto"
	"github.com/coldforge/vault/internal/models"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type Handlers struct {
	authService  *auth.AuthService
	vaultService VaultService // We'll define this interface
}

// VaultService interface for vault operations
type VaultService interface {
	GetVault(userID uuid.UUID) (*models.VaultResponse, error)
	UpdateVault(userID uuid.UUID, data []byte, version int) (*models.VaultResponse, error)
}

func NewHandlers(authService *auth.AuthService, vaultService VaultService) *Handlers {
	return &Handlers{
		authService:  authService,
		vaultService: vaultService,
	}
}

// Health check endpoint
func (h *Handlers) HealthCheck(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":    "healthy",
		"timestamp": gin.H{"unix": gin.H{"seconds": 1}}["unix"],
		"version":   "1.0.0",
	})
}

// Register new user
func (h *Handlers) Register(c *gin.Context) {
	var req models.RegisterRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid request format").Abort(c)
		return
	}

	// Validate request
	if req.Method == "" {
		errors.BadRequest(errors.CodeValidationFailed, "Method is required").Abort(c)
		return
	}

	if len(req.VaultData) == 0 {
		errors.BadRequest(errors.CodeValidationFailed, "Vault data is required").Abort(c)
		return
	}

	// Register user
	response, err := h.authService.RegisterUser(&req)
	if err != nil {
		switch err {
		case auth.ErrUserExists:
			errors.Conflict(errors.CodeResourceExists, "User already exists").Abort(c)
		case auth.ErrInvalidAuthMethod:
			errors.BadRequest(errors.CodeValidationFailed, "Invalid authentication method").Abort(c)
		case auth.ErrClientOutdated:
			errors.BadRequest(codeClientOutdated, msgClientOutdated).Abort(c)
		case auth.ErrPasswordNotAccepted, auth.ErrInvalidAuthKey, auth.ErrKeyProofRequired:
			errors.BadRequest(errors.CodeValidationFailed, err.Error()).Abort(c)
		default:
			errors.InternalError(errors.CodeInternalError, "Registration failed").Abort(c)
		}
		return
	}

	c.JSON(http.StatusCreated, response)
}

// codeAuthUpgradeRequired tells the web client to repeat an email sign-in
// once with the password alongside the auth key (see auth.loginEmailUser).
const codeAuthUpgradeRequired = "AUTH_UPGRADE_REQUIRED"

// codeClientOutdated: the page must be reloaded before it can do this.
const (
	codeClientOutdated = "CLIENT_OUTDATED"
	msgClientOutdated  = "This page is out of date. Reload it and try again."
)

// Login user
func (h *Handlers) Login(c *gin.Context) {
	var req models.LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid request format").Abort(c)
		return
	}

	// Validate request
	if req.Method == "" {
		errors.BadRequest(errors.CodeValidationFailed, "Method is required").Abort(c)
		return
	}

	// Handle different authentication methods
	switch req.Method {
	case "email":
		response, err := h.authService.LoginUser(&req)
		if err != nil {
			switch err {
			case auth.ErrInvalidCredentials:
				// Unknown email and wrong key: one status, one body.
				errors.Unauthorized(errors.CodeAuthInvalid, "Invalid email or password").Abort(c)
			case auth.ErrAuthUpgradeRequired:
				errors.Conflict(codeAuthUpgradeRequired, "Sign in once more to finish upgrading this account").Abort(c)
			case auth.ErrInvalidAuthKey:
				errors.BadRequest(errors.CodeValidationFailed, err.Error()).Abort(c)
			default:
				errors.InternalError(errors.CodeInternalError, "Login failed").Abort(c)
			}
			return
		}
		c.JSON(http.StatusOK, response)

	case "nostr":
		if req.NostrPubkey == nil || req.SignedEvent == nil {
			errors.BadRequest(errors.CodeValidationFailed, "Nostr authentication requires nostr_pubkey and signed_event").Abort(c)
			return
		}

		user, token, err := h.authService.AuthenticateWithNostr(*req.NostrPubkey, *req.SignedEvent)
		if stderrors.Is(err, auth.ErrClientOutdated) {
			errors.BadRequest(codeClientOutdated, msgClientOutdated).Abort(c)
			return
		}
		if err != nil {
			errors.Unauthorized(errors.CodeAuthInvalid, "Nostr authentication failed").Abort(c)
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"token":      token,
			"user":       user,
			"expires_at": time.Now().Add(24 * time.Hour),
		})

	case "lightning":
		// Handle Lightning LNURL-auth authentication
		h.handleLightningLogin(c, &req)

	default:
		errors.BadRequest(errors.CodeValidationFailed, "Invalid authentication method").Abort(c)
	}
}

// Logout user
func (h *Handlers) Logout(c *gin.Context) {
	// Extract token from authorization header
	token := extractTokenFromHeader(c.GetHeader("Authorization"))
	if token == "" {
		errors.BadRequest(errors.CodeAuthInvalid, "Invalid authorization header").Abort(c)
		return
	}

	// Revoke session
	err := h.authService.RevokeSession(token)
	if err != nil {
		errors.InternalError(errors.CodeInternalError, "Logout failed").Abort(c)
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Logged out successfully"})
}

// Generate Nostr challenge
func (h *Handlers) NostrChallenge(c *gin.Context) {
	var req struct {
		PublicKey string `json:"public_key" binding:"required"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid request format").Abort(c)
		return
	}

	// Keys are compared as lower-case hex, the form signed events carry.
	req.PublicKey = strings.ToLower(req.PublicKey)

	// A Nostr public key: 64 hex characters naming a point on the curve.
	if len(req.PublicKey) != 64 {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid public key format").Abort(c)
		return
	}
	if _, err := crypto.NostrPublicKeyFromHex(req.PublicKey); err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid public key format").Abort(c)
		return
	}

	// For Nostr authentication, we don't require existing user - create challenge for any valid pubkey
	challenge, err := h.authService.GenerateNostrChallengePublic(req.PublicKey)
	if err != nil {
		errors.InternalError(errors.CodeInternalError, "Challenge generation failed").Abort(c)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"challenge":  challenge.Value,
		"expires_at": challenge.ExpiresAt,
	})
}

// LightningChallenge generates an LNURL-auth k1 challenge for Lightning Address authentication
func (h *Handlers) LightningChallenge(c *gin.Context) {
	var req struct {
		LightningAddress string `json:"lightning_address" binding:"required"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid request format").Abort(c)
		return
	}

	// Validate Lightning Address format (basic: contains @)
	if !strings.Contains(req.LightningAddress, "@") {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid Lightning Address format (expected user@domain)").Abort(c)
		return
	}

	// Generate LNURL-auth k1 challenge
	challenge, err := h.authService.GenerateLightningChallenge(req.LightningAddress)
	if stderrors.Is(err, auth.ErrLightningDisabled) {
		errors.ServiceUnavailable(errors.CodeServiceUnavailable, "Lightning login is disabled", 0).Abort(c)
		return
	}
	if err != nil {
		errors.InternalError(errors.CodeInternalError, fmt.Sprintf("Challenge generation failed: %v", err)).Abort(c)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"k1":         challenge.Value,
		"expires_at": challenge.ExpiresAt,
		"lnurl":      fmt.Sprintf("lnurl://auth?k1=%s&tag=login", challenge.Value),
	})
}

// Get user profile
func (h *Handlers) GetProfile(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		errors.Unauthorized(errors.CodeAuthRequired, "User not found in context").Abort(c)
		return
	}

	c.JSON(http.StatusOK, gin.H{"user": user})
}

// Get user's vault
func (h *Handlers) GetVault(c *gin.Context) {
	userIDStr, exists := c.Get("userID")
	if !exists {
		errors.Unauthorized(errors.CodeAuthRequired, "User ID not found").Abort(c)
		return
	}

	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid user ID").Abort(c)
		return
	}

	vault, err := h.vaultService.GetVault(userID)
	if err != nil {
		errors.InternalError(errors.CodeInternalError, "Failed to retrieve vault").Abort(c)
		return
	}

	c.JSON(http.StatusOK, vault)
}

// Update user's vault
func (h *Handlers) UpdateVault(c *gin.Context) {
	userIDStr, exists := c.Get("userID")
	if !exists {
		errors.Unauthorized(errors.CodeAuthRequired, "User ID not found").Abort(c)
		return
	}

	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid user ID").Abort(c)
		return
	}

	var req struct {
		EncryptedData []byte `json:"encrypted_data" binding:"required"`
		// NOT `binding:"required"`. Go's validator treats required on an int as
		// "must not be the zero value", so it rejects version 0 — which is
		// exactly what a vault that has never been saved has. Combined with the
		// web client omitting the field entirely, every save returned 400
		// "Invalid request format" and no item could be added.
		// min=0 keeps the field validated (no negatives) while allowing 0.
		Version int `json:"version" binding:"min=0"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		// Surface WHY the payload was rejected. The bare "Invalid request
		// format" told the client nothing, which is why a missing `version`
		// field looked like an encryption or auth problem for so long.
		errors.BadRequest(errors.CodeInvalidInput, "Invalid request format: "+err.Error()).Abort(c)
		return
	}

	vault, err := h.vaultService.UpdateVault(userID, req.EncryptedData, req.Version)
	if err != nil {
		errors.InternalError(errors.CodeInternalError, "Failed to update vault").Abort(c)
		return
	}

	c.JSON(http.StatusOK, vault)
}

// Get API info
func (h *Handlers) GetAPIInfo(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"name":         "Cloistr Vault API",
		"version":      "1.0.0",
		"auth_methods": []string{"email", "nostr", "lightning", "webauthn"},
		"endpoints": gin.H{
			"auth": gin.H{
				"register":            "/api/v1/auth/register",
				"login":               "/api/v1/auth/login",
				"logout":              "/api/v1/auth/logout",
				"nostr_challenge":     "/api/v1/auth/nostr/challenge",
				"lightning_challenge": "/api/v1/auth/lightning/challenge",
				"recover":             "/api/v1/auth/recover",
			},
			"webauthn": gin.H{
				"login_begin":        "/api/v1/auth/webauthn/login/begin",
				"login_discoverable": "/api/v1/auth/webauthn/login/begin/discoverable",
				"login_finish":       "/api/v1/auth/webauthn/login/finish",
				"register_begin":     "/api/v1/user/webauthn/register/begin",
				"register_finish":    "/api/v1/user/webauthn/register/finish",
				"credentials":        "/api/v1/user/webauthn/credentials",
			},
			"nip05": gin.H{
				"lookup":    "/api/v1/nip05/lookup",
				"verify":    "/api/v1/nip05/verify",
				"wellknown": "/.well-known/nostr.json",
			},
			"user": gin.H{
				"profile": "/api/v1/user/profile",
			},
			"vault": gin.H{
				"get":    "/api/v1/vault",
				"update": "/api/v1/vault",
			},
			"folders": gin.H{
				"list":    "/api/v1/folders",
				"create":  "/api/v1/folders",
				"get":     "/api/v1/folders/:id",
				"update":  "/api/v1/folders/:id",
				"delete":  "/api/v1/folders/:id",
				"reorder": "/api/v1/folders/reorder",
			},
			"entries": gin.H{
				"list":       "/api/v1/entries",
				"create":     "/api/v1/entries",
				"get":        "/api/v1/entries/:id",
				"update":     "/api/v1/entries/:id",
				"delete":     "/api/v1/entries/:id",
				"record_use": "/api/v1/entries/:id/usage",
				"secrets": gin.H{
					"list":    "/api/v1/entries/:id/secrets",
					"add":     "/api/v1/entries/:id/secrets",
					"update":  "/api/v1/entries/:id/secrets/:secretId",
					"delete":  "/api/v1/entries/:id/secrets/:secretId",
					"reorder": "/api/v1/entries/:id/secrets/reorder",
				},
			},
			"password": gin.H{
				"generate": "/api/v1/password/generate",
				"history":  "/api/v1/password/history",
			},
			"recovery": gin.H{
				"status":     "/api/v1/recovery/status",
				"regenerate": "/api/v1/recovery/regenerate",
			},
		},
	})
}

// RecoverAccount handles account recovery using a recovery code
func (h *Handlers) RecoverAccount(c *gin.Context) {
	var req models.RecoveryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid request format").Abort(c)
		return
	}

	response, err := h.authService.RecoverAccount(&req)
	if err != nil {
		switch {
		case stderrors.Is(err, auth.ErrInvalidAuthKey):
			errors.BadRequest(errors.CodeValidationFailed, err.Error()).Abort(c)
		// Unknown email and bad code look the same, so this does not reveal
		// which emails have accounts.
		case stderrors.Is(err, auth.ErrUserNotFound), strings.Contains(err.Error(), "invalid recovery code"):
			errors.Unauthorized(errors.CodeAuthInvalid, "Invalid email or recovery code").Abort(c)
		default:
			errors.InternalError(errors.CodeInternalError, "Account recovery failed").Abort(c)
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":    "Account recovered successfully",
		"token":      response.Token,
		"user":       response.User,
		"expires_at": response.ExpiresAt,
	})
}

// GetRecoveryStatus returns the status of recovery codes for the authenticated user
func (h *Handlers) GetRecoveryStatus(c *gin.Context) {
	userIDStr, exists := c.Get("userID")
	if !exists {
		errors.Unauthorized(errors.CodeAuthRequired, "User ID not found").Abort(c)
		return
	}

	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid user ID").Abort(c)
		return
	}

	recoveryService := h.authService.GetRecoveryService()
	codes, err := recoveryService.GetCodeStatus(userID)
	if err != nil {
		errors.InternalError(errors.CodeInternalError, "Failed to get recovery status").Abort(c)
		return
	}

	// Count used and remaining
	var used, remaining int
	for _, code := range codes {
		if code.Used {
			used++
		} else {
			remaining++
		}
	}

	c.JSON(http.StatusOK, models.RecoveryStatusResponse{
		Total:     len(codes),
		Remaining: remaining,
		Used:      used,
	})
}

// RegenerateRecoveryCodes generates new recovery codes for the authenticated user
func (h *Handlers) RegenerateRecoveryCodes(c *gin.Context) {
	userIDStr, exists := c.Get("userID")
	if !exists {
		errors.Unauthorized(errors.CodeAuthRequired, "User ID not found").Abort(c)
		return
	}

	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid user ID").Abort(c)
		return
	}

	recoveryService := h.authService.GetRecoveryService()
	codes, err := recoveryService.RegenerateCodes(userID)
	if err != nil {
		errors.InternalError(errors.CodeInternalError, "Failed to regenerate recovery codes").Abort(c)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"codes":   codes.Codes,
		"warning": codes.Warning,
	})
}

// handleLightningLogin handles Lightning LNURL-auth authentication
func (h *Handlers) handleLightningLogin(c *gin.Context, req *models.LoginRequest) {
	// Extract Lightning-specific fields from the request
	// These are passed via the generic login request
	lightningAddress := ""
	signature := ""
	k1 := ""
	linkingKey := ""

	// Get from dedicated fields if available
	if req.LightningAddress != nil {
		lightningAddress = *req.LightningAddress
	}
	if req.Signature != nil {
		signature = *req.Signature
	}
	if req.Challenge != nil {
		k1 = *req.Challenge // k1 is sent in challenge field
	}
	if req.LinkingKey != nil {
		linkingKey = *req.LinkingKey
	}

	// Validate required fields
	if lightningAddress == "" || signature == "" || k1 == "" || linkingKey == "" {
		errors.BadRequest(errors.CodeValidationFailed, "Lightning authentication requires lightning_address, signature, challenge (k1), and linking_key").Abort(c)
		return
	}

	user, token, err := h.authService.AuthenticateWithLightning(lightningAddress, signature, k1, linkingKey)
	if stderrors.Is(err, auth.ErrLightningDisabled) {
		errors.ServiceUnavailable(errors.CodeServiceUnavailable, "Lightning login is disabled", 0).Abort(c)
		return
	}
	if err != nil {
		errors.Unauthorized(errors.CodeAuthInvalid, "Lightning authentication failed").Abort(c)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"token":      token,
		"user":       user,
		"expires_at": time.Now().Add(24 * time.Hour),
	})
}

// VerifyNIP05 verifies and links a NIP-05 address to the authenticated user
func (h *Handlers) VerifyNIP05(c *gin.Context) {
	userIDStr, exists := c.Get("userID")
	if !exists {
		errors.Unauthorized(errors.CodeAuthRequired, "User ID not found").Abort(c)
		return
	}

	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid user ID").Abort(c)
		return
	}

	var req struct {
		NIP05Address string `json:"nip05_address" binding:"required"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid request format").Abort(c)
		return
	}

	// Verify the NIP-05 address
	err = h.authService.VerifyNIP05(userID, req.NIP05Address)
	if err != nil {
		errors.BadRequest(errors.CodeValidationFailed, fmt.Sprintf("NIP-05 verification failed: %v", err)).Abort(c)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":       "NIP-05 address verified successfully",
		"nip05_address": req.NIP05Address,
	})
}

// LookupNIP05 looks up a NIP-05 address and returns the associated pubkey
func (h *Handlers) LookupNIP05(c *gin.Context) {
	address := c.Query("address")
	if address == "" {
		errors.BadRequest(errors.CodeValidationFailed, "address query parameter is required").Abort(c)
		return
	}

	pubkey, relays, err := h.authService.LookupNIP05(address)
	if err != nil {
		errors.NotFound(errors.CodeResourceNotFound, fmt.Sprintf("NIP-05 lookup failed: %v", err)).Abort(c)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"nip05_address": address,
		"pubkey":        pubkey,
		"relays":        relays,
	})
}

// GetNostrJSON serves the .well-known/nostr.json endpoint for NIP-05 verification
func (h *Handlers) GetNostrJSON(c *gin.Context) {
	// Get the name query parameter (optional per NIP-05 spec)
	name := c.Query("name")

	// Get the domain from request (for multi-domain support)
	domain := c.Request.Host
	if strings.Contains(domain, ":") {
		domain = strings.Split(domain, ":")[0]
	}

	// Get NIP-05 data
	data, err := h.authService.GetNostrJSON(c.Request.Context(), domain)
	if err != nil {
		errors.InternalError(errors.CodeInternalError, "Failed to get NIP-05 data").Abort(c)
		return
	}

	// If name is specified, filter to just that user
	if name != "" {
		if pubkey, exists := data.Names[name]; exists {
			filteredData := &auth.NIP05Response{
				Names: map[string]string{name: pubkey},
			}
			if relays, ok := data.Relays[pubkey]; ok {
				filteredData.Relays = map[string][]string{pubkey: relays}
			}
			data = filteredData
		} else {
			// Return empty response if name not found
			data = &auth.NIP05Response{
				Names:  map[string]string{},
				Relays: map[string][]string{},
			}
		}
	}

	// Set CORS headers per NIP-05 spec
	c.Header("Access-Control-Allow-Origin", "*")
	c.Header("Access-Control-Allow-Methods", "GET")
	c.Header("Content-Type", "application/json")

	c.JSON(http.StatusOK, data)
}

// Helper functions
func extractTokenFromHeader(authHeader string) string {
	if authHeader == "" {
		return ""
	}

	parts := strings.Split(authHeader, " ")
	if len(parts) != 2 || parts[0] != "Bearer" {
		return ""
	}

	return parts[1]
}
