package notify_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/notify"
)

// TestSigningKeyNoticeDedupeKey checks that the time is a part of the dedupe
// key. After a restore, a version comes a second time for another change, and
// the outbox must not drop the notice of that change as a repeat.
func TestSigningKeyNoticeDedupeKey(t *testing.T) {
	t.Parallel()

	keyOf := func(version, at int64) string {
		var (
			s notify.Sink
			e audit.Entry
		)

		s.ID, s.Kind, s.SecretRefs = "snk-1", notify.SinkWebhook, []string{"url", "k1", "k2"}
		e.At = time.UnixMilli(at)

		n, changed := s.SigningKeyNotice([]string{"url", "k1"}, version, e)
		if !changed {
			t.Fatal("a second key gives no notice")
		}

		return n.DedupeKey
	}

	first := keyOf(2, 1000)

	if again := keyOf(2, 1000); again != first {
		t.Error("one change has two dedupe keys")
	}

	if keyOf(2, 1001) == first {
		t.Error("two changes at different times have the same dedupe key")
	}

	if keyOf(3, 1000) == first {
		t.Error("two versions have the same dedupe key")
	}
}
