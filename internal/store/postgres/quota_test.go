package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"os"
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
