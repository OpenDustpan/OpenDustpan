package uploadstage_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
)

// seedStore is a SQLite store with the seed of the item key suites. The store has
// no method that writes a record with no item, so the seed writes the row with SQL.
// It makes the checks of the store in one transaction: the fence, the namespace of
// the record, the start of the attempt, and the deadline of the key before the
// write and before the commit.
type seedStore struct {
	*sqlite.Store

	raw *sql.DB
	// now is the clock of the deadline checks.
	now func() time.Time
}

// newSeedStore returns st with a seed that writes to the database file path.
func newSeedStore(t *testing.T, st *sqlite.Store, path string) *seedStore {
	t.Helper()

	raw, err := sql.Open("sqlite3", "file:"+path+"?_txlock=immediate&_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := raw.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	})

	return &seedStore{Store: st, raw: raw, now: time.Now}
}

// SeedItemKey implements secrettest.ItemKeyStore.
func (s *seedStore) SeedItemKey(
	ctx context.Context, p secret.PreparedItemKey, fence namespace.Fence,
) (secret.ItemKey, error) {
	if err := s.seed(ctx, p, fence); err != nil {
		return secret.ItemKey{}, fmt.Errorf("seed item key: %w", err)
	}

	return s.GetItemKey(ctx, p.Ref())
}

// seed writes the record of p in one transaction under fence.
func (s *seedStore) seed(ctx context.Context, p secret.PreparedItemKey, fence namespace.Fence) error {
	if err := codec.CheckNewItemKey(p.Record(), fence); err != nil {
		return err
	}

	tx, err := s.raw.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}

	if err = s.insert(ctx, tx, p, fence); err != nil {
		return errors.Join(err, tx.Rollback())
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	return nil
}

func (s *seedStore) insert(
	ctx context.Context, tx *sql.Tx, p secret.PreparedItemKey, fence namespace.Fence,
) error {
	var version int64

	err := tx.QueryRowContext(ctx, "SELECT failover_version FROM namespaces WHERE name = ?",
		fence.Namespace.String()).Scan(&version)
	if err != nil {
		return fmt.Errorf("select failover version: %w", err)
	}

	if version != fence.FailoverVersion {
		return namespace.ErrFenced
	}

	if deadlineErr := secret.CheckAttemptDeadline(p.Deadline(), s.now()); deadlineErr != nil {
		return deadlineErr
	}

	databaseNow, err := s.DatabaseNow(ctx)
	if err != nil {
		return err
	}

	if startErr := secret.CheckAttemptStarted(p.Started(), databaseNow); startErr != nil {
		return startErr
	}

	r := codec.ToItemKeyRow(p.Record())

	_, err = tx.ExecContext(ctx,
		`INSERT INTO item_keys (id, namespace_id, scope_id, kind, item, wrapper_id, created_at_ms,
		                        shredded_at_ms, blob_version, blob_size, blob_md5, blob_attempt)
		 SELECT ?, n.id, ?, ?, ?, ?, ?, 0, ?, ?, ?, ? FROM namespaces AS n WHERE n.name = ?
		 ON CONFLICT (namespace_id, scope_id, kind, item) DO NOTHING`,
		r.ID, r.ScopeID, r.Kind, r.Item, r.WrapperID, r.CreatedAtMs, r.BlobVersion, r.BlobSize, r.BlobMd5,
		r.BlobAttempt, r.Namespace)
	if err != nil {
		return fmt.Errorf("insert item key: %w", err)
	}

	return secret.CheckAttemptDeadline(p.Deadline(), s.now())
}

// TestSeedStoreConformance proves that the seed refuses what the store refuses.
func TestSeedStoreConformance(t *testing.T) {
	t.Parallel()

	secrettest.RunItemKeys(t, func(t *testing.T) secrettest.ItemKeyStore {
		t.Helper()

		path := filepath.Join(t.TempDir(), "seed.db")

		st, err := sqlite.Open(t.Context(), path)
		if err != nil {
			t.Fatalf("open the store: %v", err)
		}

		t.Cleanup(func() {
			if closeErr := st.Close(); closeErr != nil {
				t.Errorf("close the store: %v", closeErr)
			}
		})

		return newSeedStore(t, st, path)
	})
}
