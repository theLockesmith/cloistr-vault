package auth

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/coldforge/vault/internal/observability"
	"github.com/google/uuid"
)

// DeletionImpact is what other people lose when an account is deleted: the
// teams it owns and the folders it shares. Items nobody else has are left out.
type DeletionImpact struct {
	Teams         []TeamLoss   `json:"teams"`
	SharedFolders []FolderLoss `json:"shared_folders"`
}

// TeamLoss is a team the account owns. Deleting the account deletes the team,
// its memberships and every folder shared into it, by any member.
type TeamLoss struct {
	ID            uuid.UUID `json:"id"`
	Name          string    `json:"name"`
	OtherMembers  int       `json:"other_members"`
	SharedFolders int       `json:"shared_folders"`
}

// FolderLoss is a share of one of the account's folders.
type FolderLoss struct {
	ID          uuid.UUID `json:"id"` // the share
	FolderName  string    `json:"folder_name"`
	TeamName    string    `json:"team_name,omitempty"`
	OtherPeople int       `json:"other_people"`
}

// Empty reports whether deleting loses nothing for anyone else.
func (d DeletionImpact) Empty() bool { return len(d.Teams) == 0 && len(d.SharedFolders) == 0 }

// DeletionAck names the teams and shares the user agreed to remove.
type DeletionAck struct {
	Teams         []uuid.UUID `json:"acknowledged_teams"`
	SharedFolders []uuid.UUID `json:"acknowledged_shared_folders"`
}

// covers reports whether ack names every item in d.
func (ack DeletionAck) covers(d DeletionImpact) bool {
	in := func(ids []uuid.UUID, id uuid.UUID) bool {
		for _, x := range ids {
			if x == id {
				return true
			}
		}
		return false
	}
	for _, t := range d.Teams {
		if !in(ack.Teams, t.ID) {
			return false
		}
	}
	for _, f := range d.SharedFolders {
		if !in(ack.SharedFolders, f.ID) {
			return false
		}
	}
	return true
}

// UnacknowledgedLossError: deleting would take something from other people
// that the request did not acknowledge. Impact lists all of it.
type UnacknowledgedLossError struct{ Impact DeletionImpact }

func (e *UnacknowledgedLossError) Error() string {
	return "deleting this account removes teams or shared folders other people use"
}

type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// DeletionImpactOf reports what other people would lose if userID were deleted.
func (a *AuthService) DeletionImpactOf(userID uuid.UUID) (DeletionImpact, error) {
	return deletionImpact(a.db, userID, false)
}

// deletionImpact reads the impact; lock holds the owned teams until the
// transaction ends, so nobody can join one (or share into it) unseen.
func deletionImpact(q querier, userID uuid.UUID, lock bool) (DeletionImpact, error) {
	impact := DeletionImpact{Teams: []TeamLoss{}, SharedFolders: []FolderLoss{}}
	if lock {
		rows, err := q.Query(`SELECT id FROM teams WHERE owner_id = $1 FOR UPDATE`, userID)
		if err != nil {
			return impact, fmt.Errorf("database error: %w", err)
		}
		_ = rows.Close()
	}
	rows, err := q.Query(`
		SELECT t.id, t.name,
		       (SELECT count(*) FROM team_members m WHERE m.team_id = t.id AND m.user_id <> $1),
		       (SELECT count(*) FROM shared_folders s WHERE s.team_id = t.id)
		FROM teams t WHERE t.owner_id = $1 ORDER BY t.name, t.id`, userID)
	if err != nil {
		return impact, fmt.Errorf("database error: %w", err)
	}
	for rows.Next() {
		var t TeamLoss
		if err := rows.Scan(&t.ID, &t.Name, &t.OtherMembers, &t.SharedFolders); err != nil {
			_ = rows.Close()
			return impact, fmt.Errorf("database error: %w", err)
		}
		if t.OtherMembers > 0 {
			impact.Teams = append(impact.Teams, t)
		}
	}
	if err := closeRows(rows); err != nil {
		return impact, err
	}

	rows, err = q.Query(`
		SELECT s.id, f.name, COALESCE(t.name, ''),
		       CASE WHEN s.team_id IS NOT NULL
		            THEN (SELECT count(*) FROM team_members m WHERE m.team_id = s.team_id AND m.user_id <> $1)
		            ELSE (CASE WHEN s.shared_with IS NOT NULL AND s.shared_with <> $1 THEN 1 ELSE 0 END)
		       END
		FROM shared_folders s
		JOIN vault_folders f ON f.id = s.folder_id
		LEFT JOIN teams t ON t.id = s.team_id
		WHERE s.shared_by = $1 OR f.user_id = $1
		ORDER BY f.name, s.id`, userID)
	if err != nil {
		return impact, fmt.Errorf("database error: %w", err)
	}
	for rows.Next() {
		var f FolderLoss
		if err := rows.Scan(&f.ID, &f.FolderName, &f.TeamName, &f.OtherPeople); err != nil {
			_ = rows.Close()
			return impact, fmt.Errorf("database error: %w", err)
		}
		if f.OtherPeople > 0 {
			impact.SharedFolders = append(impact.SharedFolders, f)
		}
	}
	return impact, closeRows(rows)
}

func closeRows(rows *sql.Rows) error {
	err := rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("database error: %w", err)
	}
	return nil
}

// DeleteAccount removes userID and everything stored for it. Every per-user
// table references users ON DELETE CASCADE (vault, entries, folders, tags,
// secrets, attachments, history, sign-in methods, passkeys, recovery codes,
// sessions, teams owned, shares and folder keys); audit_logs and
// auth_challenges do not, so their rows go first.
//
// If other people would lose a team or shared folder that ack does not name,
// nothing is deleted and an *UnacknowledgedLossError is returned. Only then,
// with the account's teams locked, is spend called (to use up the
// confirmation proof); an error from it stops the deletion. Returns
// ErrUserNotFound if there is no such account.
func (a *AuthService) DeleteAccount(userID uuid.UUID, ack DeletionAck, spend func() error) error {
	tx, err := a.db.Begin()
	if err != nil {
		return fmt.Errorf("database error: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	impact, err := deletionImpact(tx, userID, true)
	if err != nil {
		return err
	}
	if !ack.covers(impact) {
		return &UnacknowledgedLossError{Impact: impact}
	}
	if err := spend(); err != nil {
		return err
	}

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
	observability.Info("account deleted", "user_id", userID.String(),
		"teams_removed", len(impact.Teams), "shares_removed", len(impact.SharedFolders))
	return nil
}

// IsUnacknowledgedLoss returns the impact if err is an *UnacknowledgedLossError.
func IsUnacknowledgedLoss(err error) (DeletionImpact, bool) {
	var e *UnacknowledgedLossError
	if errors.As(err, &e) {
		return e.Impact, true
	}
	return DeletionImpact{}, false
}
