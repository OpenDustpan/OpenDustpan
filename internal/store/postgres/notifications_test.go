package postgres_test

import (
	"errors"
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	storefixture "opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/namespace"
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

		return notifytest.Harness{
			Outbox: st, Subscriptions: st, Sinks: st, Deliveries: st, Domain: sinkDomain{s: s},
			Objects: nil, Units: nil,
		}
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

		return notifytest.Harness{
			Outbox: st, Subscriptions: wired, Sinks: s.NotificationSinks(), Deliveries: st, Domain: sinkDomain{s: s},
			Objects: nil, Units: nil,
		}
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
		"notifications": failNoticeInsert,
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

func TestBreakGlassDeleteNoticeStore(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL test database is not configured")
	}
	principaltest.RunBreakGlassDeleteNoticeStore(t, func(t *testing.T) (principal.Store, notify.Outbox) {
		t.Helper()
		s := open(t, base)
		out := s.Notifications()
		return s, out
	})
}

func TestBreakGlassDeleteNoticeStoreRollback(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL test database is not configured")
	}
	for table, ddl := range map[string]string{
		"notifications": failNoticeInsert,
		"audit_entries": `CREATE FUNCTION fail_disable() RETURNS trigger LANGUAGE plpgsql AS
 $$ BEGIN RAISE EXCEPTION 'injected disable failure'; END $$;
 CREATE TRIGGER fail_disable BEFORE INSERT ON audit_entries
 FOR EACH ROW EXECUTE FUNCTION fail_disable()`,
	} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			s := open(t, base)
			principaltest.RunBreakGlassDeleteNoticeRollback(t, s, s.Notifications(), func() {
				if err := s.ExecForTest(t.Context(), ddl); err != nil {
					t.Fatal("create the failure trigger")
				}
			}, table)
		})
	}
}

const failNoticeInsert = `CREATE FUNCTION fail_disable() RETURNS trigger LANGUAGE plpgsql AS
 $$ BEGIN RAISE EXCEPTION 'injected disable failure'; END $$;
 CREATE TRIGGER fail_disable BEFORE INSERT ON notifications
 FOR EACH ROW EXECUTE FUNCTION fail_disable()`

// FailExpiryNotice aborts the outbox insert until the test retries the expiry.
func (s *revocationStore) FailExpiryNotice(t *testing.T) func() {
	t.Helper()
	if err := s.ExecForTest(t.Context(), failNoticeInsert); err != nil {
		t.Fatal("install notification failure")
	}
	return func() {
		const drop = `DROP TRIGGER fail_disable ON notifications; DROP FUNCTION fail_disable()`
		if err := s.ExecForTest(t.Context(), drop); err != nil {
			t.Fatal("remove notification failure")
		}
	}
}

// SeedExpiryNotice stores an existing key before the backup.
func (s *revocationStore) SeedExpiryNotice(t *testing.T, n notify.Notification) {
	t.Helper()
	var fence namespace.Fence
	err := s.Notifications().Append(t.Context(), fence, []notify.Notification{n})
	if err != nil {
		t.Fatal(err)
	}
}

// TestBreakGlassNamespaceNoticeEmptyID sends a namespace copy with an empty
// namespace ID straight to the helper of the disable transaction. The helper
// refuses it with notify.ErrInvalid, and no notice exists in any scope.
func TestBreakGlassNamespaceNoticeEmptyID(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL test database is not configured")
	}
	s := open(t, base)
	const target = "prn-target"
	n, err := principal.BreakGlassDisableNotice(target, principal.NoticeActorBootstrap,
		principal.NoticeActorBootstrap, time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	err = postgres.AppendBreakGlassNamespaceNoticeForTest(t.Context(), s, "", "team", n)
	if !errors.Is(err, notify.ErrInvalid) {
		t.Fatalf("append error = %v, want notify.ErrInvalid", err)
	}
	count, err := s.CountDisableNoticesForTest(t.Context())
	if err != nil || count != 0 {
		t.Fatalf("disable notices = %d, %v; want 0", count, err)
	}
}

// TestNotificationFilterObjectsConformance runs the suite of the reads of the
// units and the collections that a notification filter names.
func TestNotificationFilterObjectsConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	notifytest.RunFilterObjects(t, func(t *testing.T) notifytest.Harness {
		t.Helper()

		s := open(t, base)
		st := s.Notifications()

		return notifytest.Harness{
			Outbox: st, Subscriptions: st, Sinks: st, Deliveries: st, Domain: sinkDomain{s: s}, Objects: st, Units: s,
		}
	})
}

func TestBreakGlassDisableNamespace(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL test database is not configured")
	}
	storefixture.RunDisableNamespace(t, func(t *testing.T) storefixture.DisableNamespaceFixture {
		t.Helper()
		s := open(t, base)
		return storefixture.DisableNamespaceFixture{
			Store: s, Outbox: s.Notifications(), Rename: unmanagedDomain{s: s}.RenameNamespace,
			ForeignKeyError: "23503",
		}
	})
}

// RenameNamespace changes the label before the backup.
func (s *revocationStore) RenameNamespace(t *testing.T, oldName, newName string) {
	t.Helper()
	unmanagedDomain{s: s.Store}.RenameNamespace(t, oldName, newName)
}
