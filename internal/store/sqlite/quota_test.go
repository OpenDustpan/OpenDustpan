package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/quota/quotatest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// quotaDomain is quotatest.Domain over a Store: it makes the namespaces and
// the fences that the counter needs, and that other ports own.
type quotaDomain struct {
	t    *testing.T
	s    *sqlite.Store
	path string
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

// CountRequestRows implements quotatest.Domain. It reads the stored rows with
// a handle of its own after the counter committed.
func (d quotaDomain) CountRequestRows(ctx context.Context, k quota.Key) (int, error) {
	conn, err := openRawDB(d.path)
	if err != nil {
		return 0, fmt.Errorf("open raw database: %w", err)
	}

	var count int

	scanErr := conn.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM quota_requests AS q
		JOIN namespaces AS n ON n.id = q.namespace_id
		WHERE n.name = ? AND q.blueprint = ? AND q.kind = ? AND q.scope = ?`,
		k.Namespace.String(), k.Blueprint, string(k.Kind), k.Scope,
	).Scan(&count)
	closeErr := conn.Close()

	if scanErr != nil {
		return 0, errors.Join(fmt.Errorf("count request rows of key %s: %w", k, scanErr), closeErr)
	}

	if closeErr != nil {
		return 0, fmt.Errorf("close raw database: %w", closeErr)
	}

	return count, nil
}

// newQuotaHarness returns one fresh store for one case of the suite.
func newQuotaHarness(t *testing.T) quotatest.Harness {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")

	copyTemplate(t, path)

	s := openPath(t, path)

	return quotatest.Harness{Counter: s.QuotaCounter(), Domain: quotaDomain{t: t, s: s, path: path}}
}

func TestQuotaCounterConformance(t *testing.T) {
	t.Parallel()

	quotatest.Run(t, newQuotaHarness)
}

// quotaTime is the time of the adapter cases.
func quotaTime() time.Time {
	return time.Unix(1_790_000_000, 0).UTC()
}

// quotaFence creates the namespace name in s and returns its fence.
func quotaFence(t *testing.T, s *sqlite.Store, name namespace.Name) namespace.Fence {
	t.Helper()

	fence, err := (quotaDomain{t: t, s: s, path: ""}).CreateNamespace(t.Context(), name)
	if err != nil {
		t.Fatalf("create namespace %s: %v", name, err)
	}

	return fence
}

// quotaUsages returns the usage of each check, and fails the test when the
// read fails.
func quotaUsages(t *testing.T, s *sqlite.Store, checks []quota.Check, at time.Time) []quota.Usage {
	t.Helper()

	got, err := s.QuotaCounter().Usage(t.Context(), checks, at)
	if err != nil {
		t.Fatalf("Usage() = %v", err)
	}

	if len(got) != len(checks) {
		t.Fatalf("Usage() gave %d usages for %d checks", len(got), len(checks))
	}

	return got
}

// refuseQuotaRequestPrune installs a trigger that makes every delete of
// quota_requests fail, through a handle of its own.
func refuseQuotaRequestPrune(t *testing.T, path string) {
	t.Helper()

	conn, err := openRawDB(path)
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}

	_, execErr := conn.ExecContext(t.Context(), `CREATE TRIGGER refuse_quota_request_prune
BEFORE DELETE ON quota_requests
BEGIN
	SELECT RAISE(ABORT, 'prune refused');
END`)
	closeErr := conn.Close()

	if execErr != nil {
		t.Fatalf("create trigger: %v", errors.Join(execErr, closeErr))
	}

	if closeErr != nil {
		t.Fatalf("close raw database: %v", closeErr)
	}
}

// TestQuotaRecordPruneFailure proves that a failing prune returns the wrapped
// error with the key and commits no request.
func TestQuotaRecordPruneFailure(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "dustpan.db")

	copyTemplate(t, path)

	s := openPath(t, path)
	fence := quotaFence(t, s, "quota-prune")
	k := quota.Key{
		Namespace: fence.Namespace,
		Blueprint: "postgres",
		Kind:      quota.KindRequests,
		Scope:     "requester:alice",
	}
	c := quota.Check{Key: k, Window: time.Hour, Max: 5}

	err := s.QuotaCounter().InTx(t.Context(), fence, func(tx quota.Tx) error {
		return tx.Record(t.Context(), quotaTime(), []quota.Check{c})
	})
	if err != nil {
		t.Fatalf("Record(first) = %v", err)
	}

	refuseQuotaRequestPrune(t, path)

	err = s.QuotaCounter().InTx(t.Context(), fence, func(tx quota.Tx) error {
		return tx.Record(t.Context(), quotaTime().Add(2*time.Hour), []quota.Check{c})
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

	got, err := (quotaDomain{t: t, s: s, path: path}).CountRequestRows(t.Context(), k)
	if err != nil {
		t.Fatalf("CountRequestRows() = %v", err)
	}

	if got != 1 {
		t.Fatalf("CountRequestRows() = %d, want the row of the first record and no committed insert", got)
	}

	if u := quotaUsages(t, s, []quota.Check{c}, quotaTime().Add(2*time.Hour))[0]; u.Requests != 0 {
		t.Fatalf("Usage() = %+v, want no request in the window", u)
	}
}
