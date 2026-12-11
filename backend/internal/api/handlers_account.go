package api

import (
	stderrors "errors"
	"io"
	"net/http"

	"git.aegis-hq.xyz/coldforge/cloistr-common/errors"
	"github.com/coldforge/vault/internal/auth"
	"github.com/coldforge/vault/internal/observability"
	"github.com/gin-gonic/gin"
)

// codeAcknowledgeSharedLoss: deleting the account removes teams or shared
// folders other people use, and the request did not name them all.
const codeAcknowledgeSharedLoss = "ACKNOWLEDGE_SHARED_LOSS"

// AccountDeletionImpact lists what other people lose if the signed-in user
// deletes their account.
func (h *Handlers) AccountDeletionImpact(c *gin.Context) {
	userID, ok := sessionUserID(c)
	if !ok {
		return
	}
	impact, err := h.authService.DeletionImpactOf(userID)
	if err != nil {
		observability.Error("deletion impact failed", "error", err)
		errors.InternalError(errors.CodeInternalError, "Could not check what deletion would remove").Abort(c)
		return
	}
	c.JSON(http.StatusOK, impact)
}

// DeleteAccount deletes the signed-in user's own account and everything stored
// for it. The account is always the session's: no request field can name
// another. It needs a live confirmation proof (checked by requireReauth, spent
// here), and if other people would lose teams or shared folders, a body that
// names each of them (see auth.DeletionAck).
func (h *Handlers) DeleteAccount(c *gin.Context) {
	userID, ok := sessionUserID(c)
	if !ok {
		return
	}
	var ack auth.DeletionAck
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	if err := c.ShouldBindJSON(&ack); err != nil && !stderrors.Is(err, io.EOF) {
		errors.BadRequest(errors.CodeInvalidInput, "Invalid request format").Abort(c)
		return
	}
	proof := c.GetHeader(reauthHeader)
	err := h.authService.DeleteAccount(userID, ack, func() error {
		return h.authService.SpendReauthProof(userID, proof, auth.ActionDeleteAccount)
	})
	if impact, ok := auth.IsUnacknowledgedLoss(err); ok {
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{
			"code":    codeAcknowledgeSharedLoss,
			"message": "Deleting your account removes teams or shared folders other people use. Review them and confirm.",
			"impact":  impact,
		})
		return
	}
	switch {
	case err == nil:
		c.Status(http.StatusNoContent)
	case stderrors.Is(err, auth.ErrReauthRequired):
		reauthError(c, err)
	case stderrors.Is(err, auth.ErrUserNotFound):
		errors.NotFound(errors.CodeUserNotFound, "Account not found").Abort(c)
	default:
		observability.Error("account deletion failed", "error", err)
		errors.InternalError(errors.CodeInternalError, "Could not delete the account").Abort(c)
	}
}
