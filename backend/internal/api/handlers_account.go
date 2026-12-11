package api

import (
	stderrors "errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"git.aegis-hq.xyz/coldforge/cloistr-common/errors"
	"github.com/coldforge/vault/internal/auth"
	"github.com/coldforge/vault/internal/observability"
)

// DeleteAccount deletes the signed-in user's own account and everything stored
// for it. The account is always the session's: no request field can name
// another. It runs only after a spent confirmation proof (see requireReauth).
func (h *Handlers) DeleteAccount(c *gin.Context) {
	userID, ok := sessionUserID(c)
	if !ok {
		return
	}
	if err := h.authService.DeleteAccount(userID); err != nil {
		if stderrors.Is(err, auth.ErrUserNotFound) {
			errors.NotFound(errors.CodeUserNotFound, "Account not found").Abort(c)
			return
		}
		observability.Error("account deletion failed", "error", err)
		errors.InternalError(errors.CodeInternalError, "Could not delete the account").Abort(c)
		return
	}
	c.Status(http.StatusNoContent)
}
