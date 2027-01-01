package postgres

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// longSchemaName returns a schema name of n bytes: a plain identifier with a
// random end, so parallel tests of a server keep their own schemas.
func longSchemaName(t *testing.T, n int) string {
	t.Helper()

	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		t.Fatalf("random schema name: %v", err)
	}

	name := "t" + hex.EncodeToString(random)
	for len(name) < n {
		name += "_x"
	}

	return name[:n]
}

// openLongSchemaStore creates a schema of n bytes in the database of base and
// returns a store that Open migrated in it.
func openLongSchemaStore(t *testing.T, n int) *Store {
	t.Helper()

	ctx := t.Context()
	base := testPostgresURL(t)
	name := longSchemaName(t, n)

	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	if _, err = conn.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	if err = conn.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}

	pgtest.DropSchemaAtCleanup(t, base, name)

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse the URL: %v", err)
	}

	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()

	s, err := Open(ctx, u.String())
	if err != nil {
		t.Fatalf("open a store in a schema of %d bytes: %v", n, err)
	}

	t.Cleanup(s.Close)

	return s
}

// restoreOwnBackup exports the store s, stages the export and applies it.
func restoreOwnBackup(t *testing.T, s *Store) error {
	t.Helper()

	ctx := t.Context()

	seed := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		Name:                "acme",
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(ctx, seed); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	sink := &keepLockSink{files: map[string]*bytes.Buffer{}}

	sum, files, err := s.ExportPortable(ctx, sink.open)
	if err != nil {
		t.Fatalf("export portable: %v", err)
	}

	if _, err = s.StagePortable(ctx, sink.read, backup.WantOf(sum), files, storetest.StageAs(t, s)); err != nil {
		t.Fatalf("stage portable: %v", err)
	}

	return s.ApplyStaging(ctx)
}

// TestRestoreWithLongLiveSchemaName proves that a restore works on each live
// schema name that Open accepts, also on a name of 56 bytes. With the suffix
// _control the name of the control schema is 64 bytes long, and PostgreSQL keeps
// 63. The cut is the same at each use, as it is for the search path of the pool,
// so the replay must not refuse such a name. (A restore of a name of 63 bytes
// fails earlier, in the swap of the schemas: that is no part of the replay.)
func TestRestoreWithLongLiveSchemaName(t *testing.T) {
	t.Parallel()

	for _, n := range []int{55, 56} {
		t.Run(fmt.Sprintf("%d bytes", n), func(t *testing.T) {
			t.Parallel()

			if err := restoreOwnBackup(t, openLongSchemaStore(t, n)); err != nil {
				t.Fatalf("restore on a live schema of %d bytes: %v", n, err)
			}
		})
	}
}
