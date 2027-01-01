package sqlite

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// renewEntry returns a valid entry of a change in the server scope.
func renewEntry() audit.Entry {
	var e audit.Entry

	e.At, e.Namespace, e.Subject, e.Object = breakGlassTestTime(), audit.ServerScope, "corp:alice", "session:ses-1"
	e.Action, e.Channel, e.Kind, e.Outcome = session.ActionRenew, audit.ChannelAPI, audit.KindChange,
		audit.OutcomeSuccess

	return e
}

// openRenewStore returns a store with the session ses-1 of the person prn-1,
// whose generation moved from 1 to 2.
func openRenewStore(t *testing.T) *Store {
	t.Helper()

	s := openBreakGlassStore(t)
	at := breakGlassTestTime()

	var p principal.Principal

	p.ID, p.Subject, p.Kind, p.Source, p.CreatedAt, p.UpdatedAt = "prn-1", "corp:alice", principal.KindPerson,
		principal.SourceOIDC, at, at

	if err := s.CreatePrincipal(t.Context(), p, renewEntry()); err != nil {
		t.Fatalf("create the person: %v", err)
	}

	var ss session.Session

	ss.ID, ss.PrincipalID, ss.Provider, ss.Generation = "ses-1", "prn-1", "corp", 1
	ss.CreatedAt, ss.LastSeenAt, ss.AuthTime = at, at, at

	if _, err := s.CreateSession(t.Context(), ss, session.Digest{1}, renewEntry()); err != nil {
		t.Fatalf("create the session: %v", err)
	}

	if _, err := s.BumpGeneration(t.Context(), "prn-1", session.BumpPassword, 1, renewEntry()); err != nil {
		t.Fatalf("bump: %v", err)
	}

	return s
}

// renewOne renews ses-1 with the generation 2.
func renewOne(t *testing.T, s *Store) error {
	t.Helper()

	var target session.Session

	target.ID, target.PrincipalID = "ses-1", "prn-1"

	return s.RenewSession(t.Context(), target, 2, session.Digest{2}, renewEntry())
}

// TestRenewSessionRefusesAnOwnerThatIsNoLivePerson changes the row of the owner
// under the store, as no service does, so only the statement can refuse.
func TestRenewSessionRefusesAnOwnerThatIsNoLivePerson(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]string{
		"deleted":  "UPDATE principals SET deleted_at_ms = 1 WHERE id = 'prn-1'",
		"disabled": "UPDATE principals SET disabled_at_ms = 1 WHERE id = 'prn-1'",
		"service":  "UPDATE principals SET kind = 'service' WHERE id = 'prn-1'",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := openRenewStore(t)
			if _, err := s.conn.ExecContext(t.Context(), change); err != nil {
				t.Fatalf("change the owner: %v", err)
			}

			if err := renewOne(t, s); err == nil {
				t.Fatal("the renewal passed, want a refusal")
			}

			if _, err := s.GetSessionByDigest(t.Context(), session.Digest{2}); !errors.Is(err, session.ErrNotFound) {
				t.Fatalf("session of the new secret = %v, want ErrNotFound", err)
			}
		})
	}
}

// waitsForLock blocks until a call of the store method waits for a lock, and
// answers true, or until the call ends with the lock held, and answers false
// with its error. It reads the stacks of the goroutines, so it needs no timer.
func waitsForLock(method string, done <-chan error) (bool, error) {
	self := ".(*Store)." + method + "("
	buf := make([]byte, 4<<20)

	for {
		select {
		case err := <-done:
			return false, err
		default:
		}

		for stack := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if strings.Contains(stack, self) && strings.Contains(stack, "sync.runtime_SemacquireRWMutexR") {
				return true, nil
			}
		}

		runtime.Gosched()
	}
}

// TestRenewSessionHoldsTheSwapLock proves that no renewal runs while a restore
// swaps the database: the browser would get the secret of a lost write.
func TestRenewSessionHoldsTheSwapLock(t *testing.T) {
	t.Parallel()

	s := openRenewStore(t)
	done := make(chan error, 1)

	s.mu.Lock()

	go func() { done <- renewOne(t, s) }()

	waits, err := waitsForLock("RenewSession", done)
	s.mu.Unlock()

	if !waits {
		t.Fatalf("the renewal ran while the swap held the lock: %v", err)
	}

	if err = <-done; err != nil {
		t.Fatalf("renewal after the swap: %v", err)
	}
}
