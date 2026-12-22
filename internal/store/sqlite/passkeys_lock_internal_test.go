package sqlite

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
)

// TestPasskeyWritesHoldTheSwapLock proves that no change of a passkey runs
// while a restore swaps the database: such a change would be lost.
func TestPasskeyWritesHoldTheSwapLock(t *testing.T) {
	t.Parallel()

	s := openBreakGlassStore(t)

	var key mfa.Passkey

	key.ID, key.PersonID, key.Name, key.CreatedAt = "pky-2", "prn-x", "laptop", breakGlassTestTime()
	key.CredentialID, key.PublicKey = []byte("credential-1"), mfatest.ValidPublicKey()

	var e audit.Entry

	e.At, e.Namespace, e.Subject, e.Object = key.CreatedAt, audit.ServerScope, "admin", "passkey:pky-2"
	e.Action, e.Channel, e.Kind, e.Outcome = "mfa:changed", audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	for name, call := range map[string]func() error{
		"add":    func() error { _, err := s.AddPasskey(t.Context(), key, 1, e); return err },
		"remove": func() error { _, err := s.RemovePasskey(t.Context(), "prn-x", "pky-1", 1, e); return err },
		"rotate": func() error { return s.RotatePasskey(t.Context(), "prn-x", "pky-1", key, e) },
	} {
		done := make(chan error, 1)

		s.mu.Lock()

		go func() { done <- call() }()

		select {
		case err := <-done:
			s.mu.Unlock()
			t.Errorf("%s ran while the swap held the lock: %v", name, err)
		case <-time.After(200 * time.Millisecond):
			s.mu.Unlock()

			if err := <-done; err == nil {
				t.Errorf("%s for an unknown person passed", name)
			}
		}
	}
}
