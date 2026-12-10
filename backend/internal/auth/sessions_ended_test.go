package auth

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	endedPubkey = "ab00000000000000000000000000000000000000000000000000000000000001"
	endedSecret = "internal-secret-for-tests"
)

// fakeSigner follows the sessions-ended contract. reply, when set, replaces
// the normal answer.
type fakeSigner struct {
	*httptest.Server
	calls atomic.Int32
	ended atomic.Value // JSON for ended_before
	reply atomic.Value // func(http.ResponseWriter)
}

func newFakeSigner(t *testing.T) *fakeSigner {
	t.Helper()
	f := &fakeSigner{}
	f.ended.Store("null")
	f.reply.Store((func(http.ResponseWriter))(nil))
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if reply := f.reply.Load().(func(http.ResponseWriter)); reply != nil {
			reply(w)
			return
		}
		pubkey := r.URL.Query().Get("pubkey")
		switch {
		case r.URL.Path != "/internal/v1/sessions-ended":
			w.WriteHeader(http.StatusNotFound)
		case r.Method != http.MethodGet:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case r.Header.Get("Authorization") != "Bearer "+endedSecret:
			w.WriteHeader(http.StatusUnauthorized)
		case len(pubkey) != 64 || pubkey != strings.ToLower(pubkey):
			w.WriteHeader(http.StatusBadRequest)
		default:
			_, _ = fmt.Fprintf(w, `{"pubkey":%q,"ended_before":%s}`, pubkey, f.ended.Load())
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeSigner) failWith(status int) {
	f.reply.Store(func(w http.ResponseWriter) { w.WriteHeader(status) })
}

// checker returns a SessionsEnded on a clock the test moves.
func (f *fakeSigner) checker() (*SessionsEnded, *time.Time) {
	now := time.Unix(1_800_000_000, 0)
	s := NewSessionsEnded(f.URL+"/", endedSecret)
	s.now = func() time.Time { return now }
	return s, &now
}

func at(unix int64) sql.NullTime { return sql.NullTime{Time: time.Unix(unix, 0), Valid: true} }

func TestSessionsEnded_ComparesSignInTime(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ended    string
		signedIn sql.NullTime
		want     bool
	}{
		{"signed in before the end", "1000", at(999), true},
		{"signed in the same second", "1000", at(1000), false},
		{"signed in after the end", "1000", at(1001), false},
		{"nothing ended", "null", at(1), false},
		{"no sign-in time, something ended", "1000", sql.NullTime{}, true},
		{"no sign-in time, nothing ended", "null", sql.NullTime{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSigner(t)
			f.ended.Store(tc.ended)
			s, _ := f.checker()
			if got := s.Ended(endedPubkey, tc.signedIn); got != tc.want {
				t.Fatalf("Ended = %v, want %v", got, tc.want)
			}
		})
	}
}

// The contract takes lowercase hex only; registration accepts either case.
func TestSessionsEnded_AsksInLowercase(t *testing.T) {
	f := newFakeSigner(t)
	f.ended.Store("1000")
	s, _ := f.checker()
	if !s.Ended(strings.ToUpper(endedPubkey), at(999)) {
		t.Fatal("an uppercase stored pubkey was not matched")
	}
}

func TestSessionsEnded_CachesForTwoMinutes(t *testing.T) {
	f := newFakeSigner(t)
	s, now := f.checker()
	s.Ended(endedPubkey, at(999))
	f.ended.Store("1000")

	*now = now.Add(2*time.Minute - time.Second)
	if s.Ended(endedPubkey, at(999)) || f.calls.Load() != 1 {
		t.Fatalf("asked again inside two minutes (%d calls)", f.calls.Load())
	}
	*now = now.Add(time.Second)
	if !s.Ended(endedPubkey, at(999)) {
		t.Fatal("still using the old answer after two minutes")
	}
}

// Every kind of failure keeps the last answer, whichever way it went.
func TestSessionsEnded_FailureKeepsLastAnswer(t *testing.T) {
	replies := map[string]func(http.ResponseWriter){
		"400":             func(w http.ResponseWriter) { w.WriteHeader(400) },
		"401":             func(w http.ResponseWriter) { w.WriteHeader(401) },
		"405":             func(w http.ResponseWriter) { w.WriteHeader(405) },
		"503":             func(w http.ResponseWriter) { w.WriteHeader(503) },
		"redirect":        func(w http.ResponseWriter) { w.Header().Set("Location", "/elsewhere"); w.WriteHeader(302) },
		"204":             func(w http.ResponseWriter) { w.WriteHeader(204) },
		"not JSON":        func(w http.ResponseWriter) { _, _ = w.Write([]byte("<html>")) },
		"no ended_before": func(w http.ResponseWriter) { _, _ = fmt.Fprintf(w, `{"pubkey":%q}`, endedPubkey) },
		"other pubkey":    func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"pubkey":"cd","ended_before":null}`)) },
		"text time":       func(w http.ResponseWriter) { _, _ = fmt.Fprintf(w, `{"pubkey":%q,"ended_before":"x"}`, endedPubkey) },
	}
	for name, reply := range replies {
		for ended, want := range map[string]bool{"1000": true, "null": false} {
			t.Run(name+" after "+ended, func(t *testing.T) {
				logs := captureLogs(t)
				f := newFakeSigner(t)
				f.ended.Store(ended)
				s, now := f.checker()
				s.Ended(endedPubkey, at(999))

				f.reply.Store(reply)
				*now = now.Add(30 * 24 * time.Hour)
				if got := s.Ended(endedPubkey, at(999)); got != want {
					t.Fatalf("Ended = %v, want the last answer (%v)", got, want)
				}
				if f.calls.Load() < 2 {
					t.Fatal("the failing signer was never asked")
				}
				if !strings.Contains(logs.String(), "using the last answer") {
					t.Fatalf("failure not logged: %q", logs.String())
				}
			})
		}
	}
}

func TestSessionsEnded_UnreachableWithoutAnAnswerAllowsAndWarns(t *testing.T) {
	logs := captureLogs(t)
	f := newFakeSigner(t)
	s, _ := f.checker()
	f.Close()
	if s.Ended(endedPubkey, at(999)) {
		t.Fatal("refused a session with the signer down and no earlier answer")
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "allowing the session") {
		t.Fatalf("not logged as a warning: %q", logs.String())
	}
}

func TestSessionsEnded_UnreachableWithAnAnswerUsesIt(t *testing.T) {
	captureLogs(t)
	f := newFakeSigner(t)
	f.ended.Store("1000")
	s, now := f.checker()
	s.Ended(endedPubkey, at(999))
	f.Close()
	*now = now.Add(time.Hour)
	if !s.Ended(endedPubkey, at(999)) {
		t.Fatal("an ended session came back while the signer was down")
	}
}

func TestSessionsEnded_OurMistakesAreErrorsAndNeverShowTheSecret(t *testing.T) {
	for status, level := range map[int]string{400: "ERROR", 401: "ERROR", 405: "WARN", 503: "WARN"} {
		logs := captureLogs(t)
		f := newFakeSigner(t)
		f.failWith(status)
		s, _ := f.checker()
		s.Ended(endedPubkey, at(999))
		if !strings.Contains(logs.String(), "level="+level) {
			t.Errorf("%d: want %s, got %q", status, level, logs.String())
		}
		if strings.Contains(logs.String(), endedSecret) {
			t.Errorf("%d: the secret is in the log", status)
		}
	}
}

// An outage must not add a timeout to every request, and must not delay the
// next answer for long once the signer is back.
func TestSessionsEnded_FailureIsRetriedAfterAPause(t *testing.T) {
	captureLogs(t)
	f := newFakeSigner(t)
	f.failWith(503)
	s, now := f.checker()
	for range 5 {
		s.Ended(endedPubkey, at(999))
	}
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("asked a failing signer %d times in one instant, want 1", n)
	}
	f.reply.Store((func(http.ResponseWriter))(nil))
	f.ended.Store("1000")
	*now = now.Add(10 * time.Second)
	if !s.Ended(endedPubkey, at(999)) {
		t.Fatal("did not ask again after the pause")
	}
}

func TestSessionsEnded_GivesUpAfterTwoSeconds(t *testing.T) {
	captureLogs(t)
	f := newFakeSigner(t)
	release := make(chan struct{})
	f.reply.Store(func(http.ResponseWriter) { <-release })
	defer close(release)
	s, _ := f.checker()
	start := time.Now()
	if s.Ended(endedPubkey, at(999)) {
		t.Fatal("refused on a timeout with no earlier answer")
	}
	if d := time.Since(start); d < 1500*time.Millisecond || d > 4*time.Second {
		t.Fatalf("gave up after %v, want about 2s", d)
	}
}
