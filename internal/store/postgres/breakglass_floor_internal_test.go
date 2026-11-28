package postgres

// This file tests the empty-scope check of CountWorkingBreakGlassInNamespace
// without a database: the store is built in the package with scripted
// queries, so the test also shows that no statement runs.

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestCountWorkingBreakGlassInNamespaceRefusesEmptyScope proves that the
// namespace count refuses an empty namespace with ErrInvalid before any
// statement runs. Without the check, the call reads the installation count
// through the namespace port and returns it with no error.
func TestCountWorkingBreakGlassInNamespaceRefusesEmptyScope(t *testing.T) {
	t.Parallel()

	tx := &scriptTx{fail: "", rows: nil, count: 2, ran: nil}
	s := new(Store)
	s.queries = db.New(tx)

	n, err := s.CountWorkingBreakGlassInNamespace(t.Context(), "", time.UnixMilli(1_700_000_000_000))
	if !errors.Is(err, principal.ErrInvalid) {
		t.Fatalf("CountWorkingBreakGlassInNamespace(\"\") = %d, %v, want an error that matches %v",
			n, err, principal.ErrInvalid)
	}

	if n != 0 {
		t.Fatalf("count after the refusal = %d, want 0", n)
	}

	if len(tx.ran) != 0 {
		t.Fatalf("statements = %v, want none", tx.ran)
	}
}
