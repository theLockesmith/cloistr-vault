package auth

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coldforge/vault/internal/observability"
)

const (
	sessionsEndedTimeout = 2 * time.Second
	// How long an answer is used before asking again: the longest a session
	// can outlive its signer account while the signer is reachable.
	sessionsEndedCacheFor = 2 * time.Minute
	// After a failed lookup, how long to go without asking about that pubkey
	// again, so a signer outage does not add the timeout to every request.
	sessionsEndedRetryAfter = 10 * time.Second
)

// SessionsEnded asks the signer whether a user's sessions were ended, by
// deleting the account or signing out everywhere. Vault sessions live 24 hours
// on their own, so without this they outlive both.
//
// A lookup that fails is never read as "nothing ended": the last answer for
// that pubkey is used, however old. With no earlier answer the session is
// allowed, because refusing would lock everyone out whenever the signer is down.
type SessionsEnded struct {
	url    string
	secret string
	client *http.Client
	now    func() time.Time

	mu      sync.Mutex
	entries map[string]sessionsEndedEntry // by pubkey
}

type sessionsEndedEntry struct {
	known       bool   // an answer was received at some point
	endedBefore *int64 // unix seconds; nil = nothing ended
	askAgain    time.Time
}

// NewSessionsEnded takes the signer's internal base URL and its API secret.
func NewSessionsEnded(baseURL, secret string) *SessionsEnded {
	return &SessionsEnded{
		url:    strings.TrimRight(baseURL, "/") + "/internal/v1/sessions-ended",
		secret: secret,
		client: &http.Client{
			Timeout: sessionsEndedTimeout,
			// Anything but a 200 is a failure, redirects included.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now:     time.Now,
		entries: make(map[string]sessionsEndedEntry),
	}
}

// Ended reports whether a session that pubkey's owner started at signedIn has
// been ended. A session with no start time counts as ended if any were.
func (s *SessionsEnded) Ended(pubkey string, signedIn sql.NullTime) bool {
	endedBefore := s.endedBefore(strings.ToLower(pubkey))
	if endedBefore == nil {
		return false
	}
	return !signedIn.Valid || signedIn.Time.Unix() < *endedBefore
}

func (s *SessionsEnded) endedBefore(pubkey string) *int64 {
	s.mu.Lock()
	entry, ok := s.entries[pubkey]
	s.mu.Unlock()
	if ok && s.now().Before(entry.askAgain) {
		return entry.endedBefore
	}

	// Not under the lock: one slow lookup must not hold up other users.
	answer, err := s.ask(pubkey)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.entries[pubkey] = sessionsEndedEntry{known: true, endedBefore: answer, askAgain: s.now().Add(sessionsEndedCacheFor)}
		return answer
	}
	// Read again: another request may have got an answer meanwhile.
	entry = s.entries[pubkey]
	if retry := s.now().Add(sessionsEndedRetryAfter); entry.askAgain.Before(retry) {
		entry.askAgain = retry
		s.entries[pubkey] = entry
	}
	logSessionsEndedFailure(err, entry.known)
	return entry.endedBefore
}

// signerStatusError is an answer other than 200.
type signerStatusError int

func (e signerStatusError) Error() string { return fmt.Sprintf("signer answered %d", int(e)) }

func logSessionsEndedFailure(err error, haveAnswer bool) {
	log := observability.Warn
	// 400 and 401 are our mistake (a bad pubkey, a wrong secret) and do not
	// clear up by themselves.
	if err == signerStatusError(http.StatusBadRequest) || err == signerStatusError(http.StatusUnauthorized) {
		log = observability.Error
	}
	if haveAnswer {
		log("sessions-ended lookup failed; using the last answer", "error", err)
	} else {
		log("sessions-ended lookup failed with no earlier answer; allowing the session", "error", err)
	}
}

func (s *SessionsEnded) ask(pubkey string) (*int64, error) {
	req, err := http.NewRequest(http.MethodGet, s.url+"?pubkey="+url.QueryEscape(pubkey), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.secret)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, signerStatusError(resp.StatusCode)
	}

	// RawMessage tells an explicit null (nothing ended) from a missing field
	// (not an answer to this question).
	var body struct {
		Pubkey      string          `json:"pubkey"`
		EndedBefore json.RawMessage `json:"ended_before"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body); err != nil {
		return nil, fmt.Errorf("unreadable signer answer: %w", err)
	}
	if body.Pubkey != pubkey || body.EndedBefore == nil {
		return nil, fmt.Errorf("signer answer is for another pubkey or has no ended_before")
	}
	if bytes.Equal(body.EndedBefore, []byte("null")) {
		return nil, nil
	}
	endedBefore, err := strconv.ParseInt(string(body.EndedBefore), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("signer ended_before is not unix seconds: %w", err)
	}
	return &endedBefore, nil
}
