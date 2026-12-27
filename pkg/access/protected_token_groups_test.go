package access_test

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// errPrincipalRead is the read error of a principal port that fails.
var errPrincipalRead = errors.New("principals unavailable")

// errSubjectsRead is the read error of a caller port that fails.
var errSubjectsRead = errors.New("memberships unavailable")

// failingPrincipalOf is a principal port whose reads of one principal fail
// after the first allow reads. It counts the reads of that principal.
type failingPrincipalOf struct {
	access.PrincipalNamespaces

	id    string
	allow int64
	reads *atomic.Int64
}

func (p failingPrincipalOf) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if id == p.id && p.reads.Add(1) > p.allow {
		return principal.Principal{}, errPrincipalRead
	}

	return p.PrincipalNamespaces.GetPrincipal(ctx, id)
}

// failingSubjects is a caller port whose membership read fails.
type failingSubjects struct {
	access.Callers
}

func (failingSubjects) SubjectsOf(context.Context, string) ([]access.Subject, error) {
	return nil, errSubjectsRead
}

// recipientOf returns the stored principal id of the fixture.
func recipientOf(t *testing.T, f *fixture, id string) principal.Principal {
	t.Helper()

	p, err := f.store.GetPrincipal(t.Context(), id)
	if err != nil {
		t.Fatalf("get principal %q: %v", id, err)
	}

	return p
}

// TestProtectedTokenGroupsFailsClosed sends a failed read to each guard of
// ProtectedTokenGroups. Each guard must refuse alone: no other check stops
// the issue.
func TestProtectedTokenGroupsFailsClosed(t *testing.T) {
	t.Parallel()

	t.Run("protection read fails", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)
		f.installationService(t, "prn-ci", "ci")
		f.installationService(t, "prn-target", "target")
		group := f.group(t, "ops", "ci")
		f.grant(t, group, access.RoleTokenManager, identity.PrincipalObject("prn-target"))

		// Count the reads of the walk of the group. The read after them is
		// the protection read of the grant on the target.
		counted := failingPrincipalOf{
			PrincipalNamespaces: f.store, id: "prn-target", allow: math.MaxInt64, reads: new(atomic.Int64),
		}
		cfg := f.reach()
		cfg.Principals = counted

		if _, err := access.GroupTargetReachOf(t.Context(), cfg, group.ID); err != nil {
			t.Fatalf("group reach = %v, want no error", err)
		}

		cfg.Principals = failingPrincipalOf{
			PrincipalNamespaces: f.store, id: "prn-target", allow: counted.reads.Load(), reads: new(atomic.Int64),
		}

		groups, err := access.ProtectedTokenGroups(t.Context(), cfg, recipientOf(t, f, "prn-ci"))
		if !errors.Is(err, errPrincipalRead) || groups != nil {
			t.Fatalf("groups = %v, %v, want the read error", groups, err)
		}
	})

	t.Run("membership read fails", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)
		f.installationService(t, "prn-ci", "ci")
		f.grant(t, f.group(t, "ops", "ci"), access.RoleInstallationOperator, identity.ServerObject())

		cfg := f.reach()
		cfg.Callers = failingSubjects{Callers: f.store}

		groups, err := access.ProtectedTokenGroups(t.Context(), cfg, recipientOf(t, f, "prn-ci"))
		if !errors.Is(err, errSubjectsRead) || groups != nil {
			t.Fatalf("groups = %v, %v, want the read error", groups, err)
		}
	})

	t.Run("recipient ID changed", func(t *testing.T) {
		t.Parallel()

		f := newFixture(t)
		f.installationService(t, "prn-ci", "ci")
		f.grant(t, f.group(t, "ops", "ci"), access.RoleInstallationOperator, identity.ServerObject())

		// The subject of ci now names another stable ID: a deleted and
		// recreated principal must not lend its memberships.
		recipient := recipientOf(t, f, "prn-ci")
		recipient.ID = "prn-recreated"

		groups, err := access.ProtectedTokenGroups(t.Context(), f.reach(), recipient)
		if !errors.Is(err, access.ErrInvalid) || groups != nil {
			t.Fatalf("groups = %v, %v, want access.ErrInvalid", groups, err)
		}
	})
}
