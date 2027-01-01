package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// revisionCounter counts the reads of a revision.
type revisionCounter struct {
	profile.Store

	revisions *atomic.Int64
}

// Revision implements profile.Store.
func (s revisionCounter) Revision(
	ctx context.Context, ns namespace.Name, id profile.ID, at profile.At,
) (profile.Revision, error) {
	s.revisions.Add(1)

	rev, err := s.Store.Revision(ctx, ns, id, at)
	if err != nil {
		return rev, fmt.Errorf("counting store: %w", err)
	}

	return rev, nil
}

// importsDoc returns a document that imports each of names.
func importsDoc(names ...string) string {
	return "imports: [" + strings.Join(names, ", ") + "]\n"
}

// saveLeaves saves count profiles with 4000 values each, whose paths have the
// prefix key, and returns their names. No profile replaces a value of another.
func saveLeaves(t *testing.T, fx jobFixture, count int, key string) []string {
	t.Helper()

	names := make([]string, 0, count)

	for i := range count {
		var doc strings.Builder

		fmt.Fprintf(&doc, "schemaVersion: 1\nvalues:\n  %sp%d:\n", key, i)

		for j := range 4000 {
			fmt.Fprintf(&doc, "    k%d: 1\n", j)
		}

		names = append(names, fmt.Sprintf("p%d", i))
		createOpenProfile(t, fx.openFixture, names[i], doc.String())
	}

	return names
}

// TestFixForUnitStopsAtItsTimeLimit fixes a profile with many imports on a slow store
// that ignores the context. The reads count, and not only the expressions.
func TestFixForUnitStopsAtItsTimeLimit(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]struct {
		each time.Duration
		want error
	}{
		"above the limit": {5 * time.Second, profile.ErrLimit},
		"below the limit": {time.Second, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				fx := newJobFixture(t)

				names := make([]string, 0, 10)

				for i := range 10 {
					names = append(names, fmt.Sprintf("p%d", i))
					createOpenProfile(t, fx.openFixture, names[i], "schemaVersion: 1\nvalues: {a: 1}\n")
				}

				fx.save(t, "root", importsDoc(names...))

				var spent atomic.Int64

				svc := rebuildOpenService(t, fx.openFixture, func(cfg *profile.Config) {
					cfg.Store = slowStore{Store: cfg.Store, each: row.each, spent: &spent}
				}, profile.WithJobs(fx.world, fx.world.LivePrincipal))

				if _, err := svc.FixForUnit(t.Context(), fx.unit); !errors.Is(err, row.want) {
					t.Fatalf("FixForUnit = %v, want %v", err, row.want)
				}

				if took := time.Duration(spent.Load()); took > profile.MaxOpenTime+3*row.each {
					t.Errorf("the start took %s, want at most %s", took, profile.MaxOpenTime)
				}
			})
		})
	}
}

// TestFixForUnitReadsARevisionOnce fixes four profiles that each import the same one.
func TestFixForUnitReadsARevisionOnce(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	createOpenProfile(t, fx.openFixture, "base", "schemaVersion: 1\nvalues: {a: 1}\n")

	for i := range 4 {
		fx.save(t, fmt.Sprintf("p%d", i), importsDoc("base"))
	}

	var reads atomic.Int64

	svc := rebuildOpenService(t, fx.openFixture, func(cfg *profile.Config) {
		cfg.Store = revisionCounter{Store: cfg.Store, revisions: &reads}
	}, profile.WithJobs(fx.world, fx.world.LivePrincipal))

	if _, err := svc.FixForUnit(t.Context(), fx.unit); err != nil {
		t.Fatal(err)
	}

	if got := reads.Load(); got != 5 {
		t.Errorf("the start read %d revisions, want 5: each one time", got)
	}
}

// TestFixForUnitLimitsItsPaths attaches a root that imports many values. A start keeps
// each path, so it has the limits of an open.
func TestFixForUnitLimitsItsPaths(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]struct {
		key  string
		text string
	}{
		"many paths": {"x", "paths together"},
		"long paths": {strings.Repeat("x", 490), "bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			names := saveLeaves(t, fx, 62, row.key)
			createOpenProfile(t, fx.openFixture, "left", "schemaVersion: 1\n"+importsDoc(names[:31]...))
			createOpenProfile(t, fx.openFixture, "right", "schemaVersion: 1\n"+importsDoc(names[31:]...))
			fx.attach(t, "left", "latest")
			fx.attach(t, "right", "latest")

			_, err := fx.svc.FixForUnit(t.Context(), fx.unit)
			if !errors.Is(err, profile.ErrLimit) || !strings.Contains(err.Error(), row.text) {
				t.Errorf("FixForUnit = %v, want ErrLimit with %q", err, row.text)
			}
		})
	}
}
