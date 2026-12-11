package api

import (
	"encoding/json"
	stderrors "errors"
	"net/http"

	"git.aegis-hq.xyz/coldforge/cloistr-common/errors"
	"github.com/coldforge/vault/internal/auth"
	"github.com/coldforge/vault/internal/observability"
	"github.com/gin-gonic/gin"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/google/uuid"
)

const (
	// reauthHeader carries the proof from POST /auth/reauth.
	reauthHeader = "X-Reauth-Proof"

	// 403, not 401: the session is fine, and the web app signs the user out on
	// a 401 from the session check.
	codeReauthRequired = "REAUTH_REQUIRED"
	codeReauthFailed   = "REAUTH_FAILED"
)

// sessionUserID returns the signed-in user, or answers 401.
func sessionUserID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.GetString("userID"))
	if err != nil {
		errors.Unauthorized(errors.CodeAuthRequired, "User ID not found").Abort(c)
		return uuid.Nil, false
	}
	return id, true
}

// requireReauth lets a request through only with a live proof for this user.
// CheckReauthProof leaves the proof usable; SpendReauthProof uses it up.
func requireReauth(check func(userID uuid.UUID, proof, action string) error, action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID, ok := sessionUserID(c)
		if !ok {
			return
		}
		if err := check(userID, c.GetHeader(reauthHeader), action); err != nil {
			reauthError(c, err)
			return
		}
		c.Next()
	}
}

func reauthError(c *gin.Context, err error) {
	switch {
	case stderrors.Is(err, auth.ErrReauthRequired):
		errors.New(codeReauthRequired, "Confirm it's you first", http.StatusForbidden).Abort(c)
	case stderrors.Is(err, auth.ErrReauthFailed):
		errors.New(codeReauthFailed, "Could not confirm it's you", http.StatusForbidden).Abort(c)
	case stderrors.Is(err, auth.ErrClientOutdated):
		errors.BadRequest(codeClientOutdated, msgClientOutdated).Abort(c)
	case stderrors.Is(err, auth.ErrAuthUpgradeRequired):
		errors.Conflict(codeAuthUpgradeRequired, "Sign out, sign in once with your password, then try again").Abort(c)
	case stderrors.Is(err, auth.ErrInvalidAuthKey), stderrors.Is(err, auth.ErrUnknownReauthAction):
		errors.BadRequest(errors.CodeValidationFailed, err.Error()).Abort(c)
	case stderrors.Is(err, auth.ErrWebAuthnNotConfigured):
		errors.ServiceUnavailable(errors.CodeServiceUnavailable, "WebAuthn not configured", 0).Abort(c)
	default:
		observability.Error("reauth check failed", "error", err)
		errors.InternalError(errors.CodeInternalError, "Could not check your confirmation").Abort(c)
	}
}

// ReauthMethods lists the ways this account can confirm it's the user.
func (h *Handlers) ReauthMethods(c *gin.Context) {
	userID, ok := sessionUserID(c)
	if !ok {
		return
	}
	methods, err := h.authService.ReauthMethods(userID)
	if err != nil {
		reauthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"methods": methods})
}

// ReauthNostrChallenge issues the challenge to sign with the account's key.
func (h *Handlers) ReauthNostrChallenge(c *gin.Context) {
	userID, ok := sessionUserID(c)
	if !ok {
		return
	}
	ch, err := h.authService.BeginReauthNostr(userID)
	if err != nil {
		reauthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"challenge":  ch.Value,
		"tag":        auth.ReauthEventTag,
		"expires_at": ch.ExpiresAt,
	})
}

// ReauthPasskeyBegin returns assertion options for the account's passkeys.
func (h *Handlers) ReauthPasskeyBegin(c *gin.Context) {
	userID, ok := sessionUserID(c)
	if !ok {
		return
	}
	options, err := h.authService.BeginReauthPasskey(userID)
	if err != nil {
		reauthError(c, err)
		return
	}
	c.JSON(http.StatusOK, options)
}

// Reauth checks one of the account's own sign-in methods and returns a proof.
func (h *Handlers) Reauth(c *gin.Context) {
	userID, ok := sessionUserID(c)
	if !ok {
		return
	}
	var req struct {
		Method      string          `json:"method" binding:"required"`
		Action      string          `json:"action"`
		AuthKey     *string         `json:"auth_key"`
		SignedEvent string          `json:"signed_event"`
		Credential  json.RawMessage `json:"credential"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAssertionBody)
	if err := c.ShouldBindJSON(&req); err != nil {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid request format").Abort(c)
		return
	}

	var proof string
	var err error
	switch req.Method {
	case "email":
		proof, err = h.authService.ReauthWithEmail(userID, req.AuthKey, req.Action)
	case "nostr":
		proof, err = h.authService.ReauthWithNostr(userID, req.SignedEvent, req.Action)
	case "passkey":
		response, parseErr := protocol.ParseCredentialRequestResponseBytes(req.Credential)
		if parseErr != nil {
			errors.BadRequest(errors.CodeInvalidInput, "Invalid credential response").Abort(c)
			return
		}
		proof, err = h.authService.ReauthWithPasskey(userID, response, req.Action)
	default:
		errors.BadRequest(errors.CodeValidationFailed, "Invalid method").Abort(c)
		return
	}
	if err != nil {
		reauthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"proof": proof})
}

// The actions a confirmation proof is for (see auth.Action*). Named here
// because route setup has a local variable called auth.
const (
	actionAddPasskey         = auth.ActionAddPasskey
	actionRemovePasskey      = auth.ActionRemovePasskey
	actionRegenerateRecovery = auth.ActionRegenerateRecovery
	actionDeleteAccount      = auth.ActionDeleteAccount
)
