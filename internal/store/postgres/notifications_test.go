package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/notifytest"
)

func TestNotificationConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	notifytest.Run(t, func(t *testing.T) notifytest.Harness {
		t.Helper()

		s := open(t, base)
		st := s.Notifications()

		return notifytest.Harness{Outbox: st, Subscriptions: st, Deliveries: st, Domain: sinkDomain{s: s}}
	})
}

func TestFetcherFound(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	notifytest.RunFetcher(t, func(t *testing.T) notifytest.FetcherHarness {
		t.Helper()

		s := open(t, base)
		st := s.Notifications()

		return notifytest.FetcherHarness{Outbox: st, Fetcher: st, Domain: sinkDomain{s: s}}
	})
}

// TestWiredSinkStoreConformance runs the suite with the sink store that the
// server uses, so there is one implementation of a sink write: the one that
// suspends the subscriptions of a changed sink.
func TestWiredSinkStoreConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	notifytest.Run(t, func(t *testing.T) notifytest.Harness {
		t.Helper()

		s := open(t, base)
		st := s.Notifications()

		wired, ok := s.NotificationSinks().(notify.Subscriptions)
		if !ok {
			t.Fatal("the wired sink store is not a notify.Subscriptions")
		}

		return notifytest.Harness{Outbox: st, Subscriptions: wired, Deliveries: st, Domain: sinkDomain{s: s}}
	})
}

// DisableNotices reads the server outbox of the revocation fixture.
func (s *revocationStore) DisableNotices(t *testing.T) []notify.Notification {
	t.Helper()
	rows, err := s.Notifications().After(t.Context(), notify.ServerScope(), 0, 2)
	if err != nil {
		t.Fatal("read the server outbox")
	}
	return rows
}
