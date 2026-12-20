package postgres

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestGrantReadsProfileFolder proves the folder read of a grant write: the
// folder of a live profile by its ID, false for a deleted or unknown
// profile and for another namespace, and a refusal of an object that is not
// a profile and of a stored name that is not a profile name.
func TestGrantReadsProfileFolder(t *testing.T) {
	t.Parallel()

	s := openKeepLockStore(t, testPostgresURL(t))
	ctx := t.Context()

	for _, stmt := range []string{
		`INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
			VALUES ('acme', 'eu-west', 1, 0, 'ns-acme')`,
		`INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
			VALUES ('beta', 'eu-west', 1, 0, 'ns-beta')`,
		`INSERT INTO profiles (namespace_id, id, name, latest, created_by, created_at_ms, updated_at_ms, deleted_at_ms,
			purge_after_ms, deletion_protection)
			VALUES ('ns-acme', 'prf-aws', 'payments/aws', 1, 'prn-1', 0, 0, 0, 0, FALSE),
			       ('ns-acme', 'prf-dev', 'dev', 1, 'prn-1', 0, 0, 0, 0, FALSE),
			       ('ns-acme', 'prf-gone', 'payments/gone', 1, 'prn-1', 0, 0, 5, 6, FALSE),
			       ('ns-acme', 'prf-bad', 'Pay/ments', 1, 'prn-1', 0, 0, 0, 0, FALSE)`,
	} {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}

	reads := grantReads{q: s.queries}

	obj := func(ns namespace.Name, id string) identity.Object {
		o, err := identity.ProfileObject(ns, id)
		if err != nil {
			t.Fatalf("profile object: %v", err)
		}

		return o
	}

	cases := []struct {
		name   string
		obj    identity.Object
		folder string
		found  bool
	}{
		{name: "two segments", obj: obj("acme", "prf-aws"), folder: "payments", found: true},
		{name: "one segment", obj: obj("acme", "prf-dev"), folder: "", found: true},
		{name: "deleted", obj: obj("acme", "prf-gone"), folder: "", found: false},
		{name: "unknown", obj: obj("acme", "prf-none"), folder: "", found: false},
		{name: "other namespace", obj: obj("beta", "prf-aws"), folder: "", found: false},
	}

	for _, tc := range cases {
		folder, found, err := reads.ProfileFolder(ctx, tc.obj)
		if err != nil || folder != tc.folder || found != tc.found {
			t.Errorf("%s: folder = %q, %t, %v, want %q, %t", tc.name, folder, found, err, tc.folder, tc.found)
		}
	}

	_, _, err := reads.ProfileFolder(ctx, identity.NamespaceObject("acme"))
	if !errors.Is(err, identity.ErrInvalidObject) {
		t.Errorf("folder of a namespace = %v, want ErrInvalidObject", err)
	}

	if _, _, err = reads.ProfileFolder(ctx, obj("acme", "prf-bad")); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("folder of a bad stored name = %v, want profile.ErrInvalid", err)
	}
}
