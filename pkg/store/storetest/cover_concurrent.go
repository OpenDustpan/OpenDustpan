package storetest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// errCoverRefused is the error of a check that refuses a write.
var errCoverRefused = errors.New("cover refused the write")

// CoverStore is what the cover concurrency suite needs: the grants, the
// principals, the memberships and the namespace fences of one installation.
type CoverStore interface {
	access.Store
	namespace.Store
	principal.Store
}

// CoverPairFactory returns two handles on one installation. A store that
// serializes its writers on one handle returns that handle twice.
type CoverPairFactory func(t *testing.T) (CoverStore, CoverStore)

// RunCoverConcurrent runs the concurrency cases of a cover check: a check
// that a grant write, a member add or a revoke runs in the transaction of
// its write must read the change that committed on the other handle first.
func RunCoverConcurrent(t *testing.T, newPair CoverPairFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, a, b CoverStore)
		name string
	}{
		{name: "a grant check sees a revoke that committed first", test: testCoverGrantSeesRevoke},
		{name: "a member add check sees a revoke that committed first", test: testCoverMemberAddSeesRevoke},
		{name: "a revoke check sees a revoke that committed first", test: testCoverRevokeSeesRevoke},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a, b := newPair(t)
			tc.test(t, a, b)
		})
	}
}

// coverAt is the time of the records of a case, to the millisecond, the
// precision that the stores keep.
func coverAt() time.Time {
	return time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)
}

// coverPrincipal stores the principal id with the subject and kind.
func coverPrincipal(
	t *testing.T, s CoverStore, id, subject string, kind principal.Kind,
) principal.Principal {
	t.Helper()

	p := principal.Principal{
		CreatedAt: coverAt(), UpdatedAt: coverAt(), ID: id, Subject: subject, DisplayName: "",
		Kind: kind, Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
		DisabledAt: time.Time{},
	}
	if err := s.CreatePrincipal(t.Context(), p, ServerChange(coverAt(), principal.Ref(id))); err != nil {
		t.Fatalf("create principal %q: %v", id, err)
	}

	return p
}

// coverGroup stores the group id with the name.
func coverGroup(t *testing.T, s CoverStore, id, name string) principal.Group {
	t.Helper()

	g := principal.Group{
		CreatedAt: coverAt(), UpdatedAt: coverAt(), ID: id, Name: name, Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := s.CreateGroup(t.Context(), g, ServerChange(coverAt(), "group:"+id)); err != nil {
		t.Fatalf("create group %q: %v", id, err)
	}

	return g
}

// coverGrantInput names one grant of a case.
type coverGrantInput struct {
	subject access.Subject
	role    string
	object  identity.Object
	id      string
}

// coverGrant stores the grant of in and returns it.
func coverGrant(t *testing.T, s CoverStore, in coverGrantInput) access.Grant {
	t.Helper()

	g := access.Grant{
		CreatedAt: coverAt(), Condition: nil, Object: in.object, ID: in.id, Role: in.role, CreatedBy: "admin",
		Subject: in.subject,
	}
	fence, e := GrantWrite(t, s, in.object, coverAt(), access.GrantRef(g))
	if err := s.CreateGrant(t.Context(), g, fence, e, nil); err != nil {
		t.Fatalf("create grant %q: %v", in.id, err)
	}

	return g
}

// coverRevoke ends the grant g.
func coverRevoke(t *testing.T, s CoverStore, g access.Grant) {
	t.Helper()

	fence, e := GrantWrite(t, s, g.Object, coverAt().Add(time.Second), access.GrantRef(g))
	if err := s.RevokeGrant(t.Context(), g.ID, fence, e, nil); err != nil {
		t.Fatalf("revoke grant %q: %v", g.ID, err)
	}
}

// testCoverGrantSeesRevoke checks that the check of a grant write reads a
// revoke of the held grant that committed on the other handle first: the
// check refuses, and the grant is not stored.
func testCoverGrantSeesRevoke(t *testing.T, a, b CoverStore) {
	t.Helper()

	ctx := t.Context()
	granter := coverPrincipal(t, a, "prn-granter", "granter", principal.KindPerson)
	held := coverGrant(t, a, coverGrantInput{
		subject: access.Subject{Kind: access.SubjectPrincipal, ID: granter.ID},
		role:    access.RoleViewer, object: identity.ServerObject(), id: "grt-held",
	})
	coverRevoke(t, b, held)

	check := func(ctx context.Context, r access.GrantReads) error {
		grants, err := r.GrantsOn(ctx, []access.Subject{held.Subject}, []identity.Object{held.Object})
		if err != nil {
			return err
		}

		if !slices.ContainsFunc(grants, func(g access.Grant) bool { return g.ID == held.ID }) {
			return access.ErrEscalation
		}

		return nil
	}

	g := access.Grant{
		CreatedAt: coverAt(), Condition: nil, Object: identity.ServerObject(), ID: "grt-new",
		Role: access.RoleViewer, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: granter.ID},
	}
	fence, e := GrantWrite(t, a, g.Object, coverAt(), access.GrantRef(g))

	if err := a.CreateGrant(ctx, g, fence, e, check); !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("grant after the revoke of the held grant: err = %v, want ErrEscalation", err)
	}

	if _, err := a.GetGrant(ctx, g.ID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("get the refused grant: err = %v, want ErrNotFound", err)
	}
}

// testCoverMemberAddSeesRevoke checks that the check of a member add reads
// a revoke of the grant of the group that committed on the other handle
// first: the check refuses, and the membership is not stored.
func testCoverMemberAddSeesRevoke(t *testing.T, a, b CoverStore) {
	t.Helper()

	ctx := t.Context()
	group := coverGroup(t, a, "grp-ops", "ops")
	member := coverPrincipal(t, a, "prn-new", "newcomer", principal.KindPerson)
	svc := coverPrincipal(t, a, "prn-svc", "svc", principal.KindService)
	held := coverGrant(t, a, coverGrantInput{
		subject: access.Subject{Kind: access.SubjectGroup, ID: group.ID},
		role:    access.RoleTokenManager, object: identity.PrincipalObject(svc.ID), id: "grt-tm",
	})
	coverRevoke(t, b, held)

	check := func(ctx context.Context, r principal.GroupReads) ([]audit.Change, error) {
		ids, err := r.ActsAs(ctx, group.ID)
		if err != nil {
			return nil, err
		}

		if len(ids) == 0 {
			return nil, access.ErrEscalation
		}

		return nil, nil
	}

	m := principal.Membership{
		AddedAt: coverAt(), SuspendedAt: time.Time{}, GroupID: group.ID, PrincipalID: member.ID,
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	entry := ServerChange(coverAt(), principal.MemberRef(group.ID, member.ID))

	if err := a.AddMember(ctx, m, entry, check); !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("add member after the revoke of the group grant: err = %v, want ErrEscalation", err)
	}

	active, err := a.IsActiveMemberOfAny(ctx, member.ID, []string{group.ID})
	if err != nil {
		t.Fatalf("read the membership: %v", err)
	}

	if active {
		t.Fatal("the membership was written after its check refused")
	}
}

// testCoverRevokeSeesRevoke checks that the check of a revoke reads a
// revoke of the held grant that committed on the other handle first: the
// check refuses, and the target grant stays current.
func testCoverRevokeSeesRevoke(t *testing.T, a, b CoverStore) {
	t.Helper()

	ctx := t.Context()
	granter := coverPrincipal(t, a, "prn-granter", "granter", principal.KindPerson)
	held := coverGrant(t, a, coverGrantInput{
		subject: access.Subject{Kind: access.SubjectPrincipal, ID: granter.ID},
		role:    access.RoleViewer, object: identity.ServerObject(), id: "grt-held",
	})
	target := coverGrant(t, a, coverGrantInput{
		subject: access.Subject{Kind: access.SubjectPrincipal, ID: granter.ID},
		role:    access.RoleAuditor, object: identity.ServerObject(), id: "grt-target",
	})
	coverRevoke(t, b, held)

	check := func(ctx context.Context, r access.GrantReads) error {
		grants, err := r.GrantsOn(ctx, []access.Subject{held.Subject}, []identity.Object{held.Object})
		if err != nil {
			return err
		}

		if !slices.ContainsFunc(grants, func(g access.Grant) bool { return g.ID == held.ID }) {
			return errCoverRefused
		}

		return nil
	}

	fence, e := GrantWrite(t, a, target.Object, coverAt().Add(time.Second), access.GrantRef(target))
	if err := a.RevokeGrant(ctx, target.ID, fence, e, check); !errors.Is(err, errCoverRefused) {
		t.Fatalf("revoke after the revoke of the held grant: err = %v, want the refusal", err)
	}

	if _, err := a.GetGrant(ctx, target.ID); err != nil {
		t.Fatalf("get the target grant after a refused revoke: %v", err)
	}
}
