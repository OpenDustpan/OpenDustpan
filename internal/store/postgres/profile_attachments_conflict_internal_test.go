package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// failingQueries ends each query with err.
type failingQueries struct {
	db.DBTX

	err error
}

func (f failingQueries) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, f.err }

// TestAttachmentsForMapsConflict proves that a restore swap that ends the read gives the
// temporary error, with no text of the driver. A start of a job can then try again.
func TestAttachmentsForMapsConflict(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	for _, code := range []string{deadlockDetected, serializationFailure} {
		var fault pgconn.PgError

		fault.Code, fault.Message = code, "private driver detail"

		var s Store

		s.queries = db.New(failingQueries{DBTX: nil, err: &fault})

		_, err = (&ProfileAttachments{store: &s}).AttachmentsFor(t.Context(), unit.WithUnitID("ws-1"))
		if !errors.Is(err, namespace.ErrUnavailable) || strings.Contains(err.Error(), fault.Message) {
			t.Errorf("AttachmentsFor with %s = %v, want ErrUnavailable with no driver text", code, err)
		}
	}
}
