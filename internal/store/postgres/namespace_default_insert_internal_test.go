package postgres

// Hostile cases for the owner check inside insertNamespaceDefault, sent
// straight to the insert in a transaction, as if namespaceDefaultEntries and
// the service did not check the default before the transaction.

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// newDefaultInsertStore opens a store with the namespaces acme and other.
func newDefaultInsertStore(t *testing.T) *Store {
	t.Helper()

	s, err := Open(t.Context(), membershipURL(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	seedAcmeAndOther(t.Context(), t, s)

	return s
}

func TestInsertNamespaceDefaultRefusesAnotherNamespace(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(d *access.NamespaceDefault)
	}{
		{"a collection of another namespace", func(d *access.NamespaceDefault) {
			d.Collection.Ref.Namespace = "other"
		}},
		{"a rule of another namespace", func(d *access.NamespaceDefault) {
			d.Rules[0].Namespace = "other"
		}},
		{"a rule that names another collection", func(d *access.NamespaceDefault) {
			d.Rules[0].CollectionID = "col-fedcba9876543210"
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			s := newDefaultInsertStore(t)

			_, d, _ := entriesFixture(t)
			tc.change(d)

			err := s.inTx(ctx, func(q *db.Queries) error {
				locked, err := auditlock.Existing(ctx, auditlock.NewOpen(q), "acme")
				if err != nil {
					return err
				}

				return insertNamespaceDefault(ctx, locked, "acme", d, nil)
			})
			if !errors.Is(err, access.ErrInvalid) {
				t.Fatalf("insertNamespaceDefault = %v, want %v", err, access.ErrInvalid)
			}

			wantNoDefaultRows(ctx, t, s)
		})
	}
}

// seedAcmeAndOther makes the namespaces acme and other, so that a default that
// reaches the wrong namespace has a namespace to write to.
func seedAcmeAndOther(ctx context.Context, t *testing.T, s *Store) {
	t.Helper()

	at := time.UnixMilli(1_700_000_000_000).UTC()

	for _, name := range []namespace.Name{"acme", "other"} {
		ns := namespace.Namespace{
			ID: namespace.NewID(), CreatedAt: at, Name: name, PrimaryInstallation: "eu-west",
			FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
		}
		if err := s.CreateNamespace(ctx, ns); err != nil {
			t.Fatalf("create namespace %q: %v", name, err)
		}
	}
}

// wantNoDefaultRows checks that no collection and no placement rule exists in
// acme or in other.
func wantNoDefaultRows(ctx context.Context, t *testing.T, s *Store) {
	t.Helper()

	for _, name := range []namespace.Name{"acme", "other"} {
		cols, err := s.ListCollections(ctx, name)
		if err != nil {
			t.Fatalf("list collections of %q: %v", name, err)
		}

		rules, err := s.ListPlacementRules(ctx, name)
		if err != nil {
			t.Fatalf("list placement rules of %q: %v", name, err)
		}

		if len(cols) != 0 || len(rules) != 0 {
			t.Fatalf("%q holds %d collections and %d rules after a refusal, want none", name, len(cols), len(rules))
		}
	}
}
