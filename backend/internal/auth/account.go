package auth

import (
	"fmt"

	"github.com/coldforge/vault/internal/observability"
	"github.com/google/uuid"
)

// DeleteAccount removes userID and everything stored for it. Every per-user
// table references users ON DELETE CASCADE (vault, entries, folders, tags,
// secrets, attachments, history, sign-in methods, passkeys, recovery codes,
// sessions, teams owned, shares and folder keys); audit_logs and
// auth_challenges do not, so their rows go first. Returns ErrUserNotFound if
// there is no such account.
func (a *AuthService) DeleteAccount(userID uuid.UUID) error {
	tx, err := a.db.Begin()
	if err != nil {
		return fmt.Errorf("database error: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, q := range []string{
		`DELETE FROM auth_challenges WHERE user_id = $1`,
		`DELETE FROM audit_logs WHERE user_id = $1`,
	} {
		if _, err := tx.Exec(q, userID); err != nil {
			return fmt.Errorf("database error: %w", err)
		}
	}
	res, err := tx.Exec(`DELETE FROM users WHERE id = $1`, userID)
	if err != nil {
		return fmt.Errorf("database error: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("database error: %w", err)
	} else if n == 0 {
		return ErrUserNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("database error: %w", err)
	}
	observability.Info("account deleted", "user_id", userID.String())
	return nil
}
