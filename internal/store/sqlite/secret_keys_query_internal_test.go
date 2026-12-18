package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// TestGetSecretKeysStatementKeepsTheNamespace sends the statement of the read of
// many keys two pairs of a namespace and a stack ID that hold no key, while
// each namespace and each stack ID holds a key with another partner. The
// statement returns no row. The adapter filters the rows by scope too, and
// this test does not use that filter.
func TestGetSecretKeysStatementKeepsTheNamespace(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := openInternalTemplated(t)
	seedCrossedKeys(t, s)

	pairs, err := json.Marshal([][2]string{{"acme", "stk-betaaaaaaaaaaaaaaaaa"}, {"beta", "stk-acmeaaaaaaaaaaaaaaaa"}})
	if err != nil {
		t.Fatalf("encode pairs: %v", err)
	}

	rows, err := s.queries.GetSecretKeys(ctx, string(pairs))
	if err != nil {
		t.Fatalf("get secret keys: %v", err)
	}

	if len(rows) != 0 {
		t.Errorf("the statement returned %d rows for the crossed pairs, want 0: %+v", len(rows), rows)
	}
}

// seedCrossedKeys makes the namespaces acme and beta, with one key each:
// (acme, stk-acmeaaaaaaaaaaaaaaaa) and (beta, stk-betaaaaaaaaaaaaaaaaa).
func seedCrossedKeys(t *testing.T, s *Store) {
	t.Helper()

	ctx := t.Context()
	at := time.UnixMilli(1_700_000_000_000).UTC()

	for _, name := range []namespace.Name{"acme", "beta"} {
		ns := namespace.Namespace{
			ID: namespace.NewID(), CreatedAt: at, Name: name, PrimaryInstallation: "eu-west",
			FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
		}
		if err := s.CreateNamespace(ctx, ns); err != nil {
			t.Fatalf("create namespace %s: %v", name, err)
		}

		id := "stk-acmeaaaaaaaaaaaaaaaa"
		if name == "beta" {
			id = "stk-betaaaaaaaaaaaaaaaaa"
		}

		scope, err := secret.NewScope(name, id)
		if err != nil {
			t.Fatalf("scope: %v", err)
		}

		key := secret.WrappedKey{CreatedAt: at, Scope: scope, WrapperID: "kek-1", Ciphertext: []byte("wrapped")}
		if _, err := s.CreateKey(ctx, key, ns.Fence()); err != nil {
			t.Fatalf("create key of %s: %v", scope, err)
		}
	}
}

// widenedKeysDB runs the statement of the read of many keys as a read of
// every key, as a faulty statement would. It passes every other statement on.
type widenedKeysDB struct {
	*sql.DB
}

func (d widenedKeysDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.HasPrefix(query, "-- name: GetSecretKeys ") {
		query = "SELECT namespace, stack_id, wrapper_id, ciphertext, created_at_ms FROM secret_keys WHERE ?1 IS NOT NULL"
	}

	rows, err := d.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}

	return rows, nil
}

// TestGetKeysDropsAKeyOfAScopeThatWasNotNamed makes the statement of the read
// of many keys return every key. The adapter returns only the key of the
// named scope: the filter of the adapter stops the fault without the
// statement.
func TestGetKeysDropsAKeyOfAScopeThatWasNotNamed(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	seedCrossedKeys(t, s)

	s.mu.Lock()
	s.queries = db.New(widenedKeysDB{DB: s.conn})
	s.mu.Unlock()

	named, err := secret.NewScope("acme", "stk-acmeaaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	got, err := s.GetKeys(t.Context(), []secret.Scope{named})
	if err != nil {
		t.Fatalf("get keys: %v", err)
	}

	if len(got) != 1 || got[0].Scope != named {
		t.Errorf("get keys with a widened statement = %+v, want only the key of %s", got, named)
	}
}
