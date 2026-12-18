package postgres

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// TestGetSecretKeysStatementKeepsTheNamespace sends the statement of the read of
// many keys a namespace and a stack ID whose pair holds no key, while each of
// them holds a key with another partner. The statement returns no row. The
// adapter filters the rows by scope too, and this test does not use that
// filter.
func TestGetSecretKeysStatementKeepsTheNamespace(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	at := time.UnixMilli(1_700_000_000_000).UTC()

	s, err := Open(ctx, membershipURL(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	for _, name := range []namespace.Name{"acme", "beta"} {
		ns := namespace.Namespace{
			ID: namespace.NewID(), CreatedAt: at, Name: name, PrimaryInstallation: "eu-west",
			FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
		}
		if nsErr := s.CreateNamespace(ctx, ns); nsErr != nil {
			t.Fatalf("create namespace %s: %v", name, nsErr)
		}

		id := "stk-acmeaaaaaaaaaaaaaaaa"
		if name == "beta" {
			id = "stk-betaaaaaaaaaaaaaaaaa"
		}

		scope, scopeErr := secret.NewScope(name, id)
		if scopeErr != nil {
			t.Fatalf("scope: %v", scopeErr)
		}

		key := secret.WrappedKey{CreatedAt: at, Scope: scope, WrapperID: "kek-1", Ciphertext: []byte("wrapped")}
		if _, keyErr := s.CreateKey(ctx, key, ns.Fence()); keyErr != nil {
			t.Fatalf("create key of %s: %v", scope, keyErr)
		}
	}

	rows, err := s.queries.GetSecretKeys(ctx, db.GetSecretKeysParams{
		Namespaces: []string{"acme"}, StackIds: []string{"stk-betaaaaaaaaaaaaaaaaa"},
	})
	if err != nil {
		t.Fatalf("get secret keys: %v", err)
	}

	if len(rows) != 0 {
		t.Errorf(
			"the statement returned %d rows for the pair (acme, stk-betaaaaaaaaaaaaaaaaa), want 0: %+v",
			len(rows),
			rows,
		)
	}
}
