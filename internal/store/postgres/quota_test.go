package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/quota/quotatest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// quotaDomain is quotatest.Domain over a Store: it makes the namespaces and
// the fences that the counter needs, and that other ports own.
type quotaDomain struct {
	t   *testing.T
	s   *postgres.Store
	url string
}

// CreateNamespace implements quotatest.Domain.
func (d quotaDomain) CreateNamespace(ctx context.Context, name namespace.Name) (namespace.Fence, error) {
	d.t.Helper()

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.UnixMilli(1_700_000_000_000).UTC(),
		Name:                name,
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := d.s.CreateNamespace(ctx, ns); err != nil {
		return namespace.Fence{}, fmt.Errorf("create namespace %s: %w", name, err)
	}

	return ns.Fence(), nil
}

// BumpFence implements quotatest.Domain.
func (d quotaDomain) BumpFence(ctx context.Context, fence namespace.Fence) (namespace.Fence, error) {
	d.t.Helper()

	if _, err := d.s.BumpFailoverVersions(ctx); err != nil {
		return namespace.Fence{}, fmt.Errorf("bump failover versions: %w", err)
	}

	ns, err := d.s.GetNamespace(ctx, fence.Namespace)
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("get namespace %s: %w", fence.Namespace, err)
	}

	return ns.Fence(), nil
}

// CountRequestRows implements quotatest.Domain. It reads the stored rows on a
// connection of its own after the counter committed.
func (d quotaDomain) CountRequestRows(ctx context.Context, k quota.Key) (int, error) {
	conn, err := pgx.Connect(ctx, d.url)
	if err != nil {
		return 0, fmt.Errorf("connect: %w", err)
	}

	var count int

	scanErr := conn.QueryRow(ctx,
		`SELECT COUNT(*) FROM quota_requests AS q
		JOIN namespaces AS n ON n.id = q.namespace_id
		WHERE n.name = $1 AND q.blueprint = $2 AND q.kind = $3 AND q.scope = $4`,
		k.Namespace.String(), k.Blueprint, string(k.Kind), k.Scope,
	).Scan(&count)
	closeErr := conn.Close(ctx)

	if scanErr != nil {
		return 0, errors.Join(fmt.Errorf("count request rows of key %s: %w", k, scanErr), closeErr)
	}

	if closeErr != nil {
		return 0, fmt.Errorf("close: %w", closeErr)
	}

	return count, nil
}

func TestQuotaCounterConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	quotatest.Run(t, func(t *testing.T) quotatest.Harness {
		t.Helper()

		schemaURL := isolatedURL(t, base)
		s := openURL(t, schemaURL)

		return quotatest.Harness{Counter: s.QuotaCounter(), Domain: quotaDomain{t: t, s: s, url: schemaURL}}
	})
}

// TestQuotaRecordPruneFailure proves that a failing prune returns the wrapped
// error with the key and commits no request.
func TestQuotaRecordPruneFailure(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL quota tests", envURL)
	}

	schemaURL := isolatedURL(t, base)
	s := openURL(t, schemaURL)
	domain := quotaDomain{t: t, s: s, url: schemaURL}

	fence, err := domain.CreateNamespace(t.Context(), "quota-prune")
	if err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	k := quota.Key{
		Namespace: fence.Namespace,
		Blueprint: "postgres",
		Kind:      quota.KindRequests,
		Scope:     "requester:alice",
	}
	c := quota.Check{Key: k, Window: time.Hour, Max: 5}
	at := time.Unix(1_790_000_000, 0).UTC()

	err = s.QuotaCounter().InTx(t.Context(), fence, func(tx quota.Tx) error {
		return tx.Record(t.Context(), at, []quota.Check{c})
	})
	if err != nil {
		t.Fatalf("Record(first) = %v", err)
	}

	refuseQuotaRequestPrune(t, s)

	err = s.QuotaCounter().InTx(t.Context(), fence, func(tx quota.Tx) error {
		return tx.Record(t.Context(), at.Add(2*time.Hour), []quota.Check{c})
	})
	if err == nil {
		t.Fatal("Record(with a failing prune) = nil, want an error")
	}

	if want := "prune quota requests of key " + k.String(); !strings.Contains(err.Error(), want) {
		t.Fatalf("Record() = %v, want text %q", err, want)
	}

	if !strings.Contains(err.Error(), "prune refused") {
		t.Fatalf("Record() = %v, want the prune failure", err)
	}

	got, err := domain.CountRequestRows(t.Context(), k)
	if err != nil {
		t.Fatalf("CountRequestRows() = %v", err)
	}

	if got != 1 {
		t.Fatalf("CountRequestRows() = %d, want the row of the first record and no committed insert", got)
	}

	requireNoRequestsInWindow(t, s, c, at.Add(2*time.Hour))
}

// refuseQuotaRequestPrune installs a trigger that makes every delete of
// quota_requests fail.
func refuseQuotaRequestPrune(t *testing.T, s *postgres.Store) {
	t.Helper()

	pool := postgres.Pool(s)

	for _, q := range []string{
		`CREATE FUNCTION refuse_quota_request_prune() RETURNS trigger LANGUAGE plpgsql AS
$$ BEGIN RAISE EXCEPTION 'prune refused'; END $$`,
		`CREATE TRIGGER refuse_quota_request_prune BEFORE DELETE ON quota_requests
FOR EACH ROW EXECUTE FUNCTION refuse_quota_request_prune()`,
	} {
		if _, err := pool.Exec(t.Context(), q); err != nil {
			t.Fatalf("create prune trigger: %v", err)
		}
	}
}

// requireNoRequestsInWindow fails the test when the check has a request in its
// window at the given time.
func requireNoRequestsInWindow(t *testing.T, s *postgres.Store, c quota.Check, at time.Time) {
	t.Helper()

	us, err := s.QuotaCounter().Usage(t.Context(), []quota.Check{c}, at)
	if err != nil {
		t.Fatalf("Usage() = %v", err)
	}

	if len(us) != 1 || us[0].Requests != 0 {
		t.Fatalf("Usage() = %+v, want no request in the window", us)
	}
}
