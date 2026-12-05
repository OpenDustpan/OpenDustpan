package postgres_test

import (
	"context"
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/breakglass/breakglasstest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// serverBaseDomain reads the audit entries of the domain above the entries
// that the install writes to the server scope at open, so the suite counts
// the entries that a case appends.
type serverBaseDomain struct {
	breakglasstest.Domain

	serverBase int
}

func (d serverBaseDomain) AuditEntries(ctx context.Context, scope namespace.Name) ([]audit.Entry, error) {
	entries, err := d.Domain.AuditEntries(ctx, scope)
	if err != nil || scope != audit.ServerScope {
		return entries, err
	}

	return entries[d.serverBase:], nil
}

// TestBreakGlassConformance runs the break-glass store suite against the
// PostgreSQL adapter. The harness reads its namespaces and audit entries
// through sinkDomain, which makes a namespace, bumps its fence and lists its
// entries.
func TestBreakGlassConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	breakglasstest.Run(t, func(t *testing.T) breakglasstest.Harness {
		t.Helper()

		s := open(t, base)

		install, err := sinkDomain{s: s}.AuditEntries(t.Context(), audit.ServerScope)
		if err != nil {
			t.Fatalf("list the entries of the install: %v", err)
		}

		return breakglasstest.Harness{
			Store:  s.BreakGlass(),
			Domain: serverBaseDomain{Domain: sinkDomain{s: s}, serverBase: len(install)},
		}
	})
}
