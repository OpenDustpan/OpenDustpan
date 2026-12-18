package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/notifytest"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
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

// DisableNotices reads one outbox of the revocation fixture.
func (s *revocationStore) DisableNotices(t *testing.T, scope notify.Scope) []notify.Notification {
	t.Helper()
	rows, err := s.Notifications().After(t.Context(), scope, 0, 3)
	if err != nil {
		t.Fatal("read the server outbox")
	}
	return rows
}

func TestBreakGlassNoticeStore(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL test database is not configured")
	}
	principaltest.RunBreakGlassNoticeStore(t, func(t *testing.T) (principal.Store, notify.Outbox) {
		t.Helper()
		s := open(t, base)
		out := s.Notifications()
		return s, out
	})
}

func TestBreakGlassNoticeStoreRollback(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL test database is not configured")
	}
	for table, ddl := range map[string]string{
		"notifications": `CREATE FUNCTION fail_disable() RETURNS trigger LANGUAGE plpgsql AS
 $$ BEGIN RAISE EXCEPTION 'injected disable failure'; END $$;
 CREATE TRIGGER fail_disable BEFORE INSERT ON notifications
 FOR EACH ROW EXECUTE FUNCTION fail_disable()`,
		"audit_entries": `CREATE FUNCTION fail_disable() RETURNS trigger LANGUAGE plpgsql AS
 $$ BEGIN RAISE EXCEPTION 'injected disable failure'; END $$;
 CREATE TRIGGER fail_disable BEFORE INSERT ON audit_entries
 FOR EACH ROW EXECUTE FUNCTION fail_disable()`,
	} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			s := open(t, base)
			principaltest.RunBreakGlassNoticeRollback(t, s, s.Notifications(), func() {
				if err := s.ExecForTest(t.Context(), ddl); err != nil {
					t.Fatal("create the failure trigger")
				}
			}, table)
		})
	}
}
