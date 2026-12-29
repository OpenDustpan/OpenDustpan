package groupclaims_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/groupclaims"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// coverReason is the reason of the refusal of the cover rule.
const coverReason = "the member does not cover the reach of the group"

// refusingCover is a cover check that refuses each add with an escalation
// error, as the access service does for a member that does not cover the reach
// of the group.
func refusingCover(context.Context, identity.Principal, string) principal.MemberCheck {
	return func(context.Context, principal.GroupReads) error {
		return fmt.Errorf("%w: %w", identity.ErrDenied, access.ErrEscalation)
	}
}

// TestApplierCoverCheckRefusesTheAdd sends each answer of the cover check to
// the applier alone, with a group that the other rules let through. A refusal,
// and a missing check, refuse the add with an audit entry and add nothing. An
// allow adds the member. Remove the cover rule of the add and the refusing
// cases fail.
func TestApplierCoverCheckRefusesTheAdd(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		cover  groupclaims.CoverCheck
		added  bool
		reason string
	}{
		{name: "a refusal", cover: refusingCover, added: false, reason: coverReason},
		{name: "no cover check", cover: nil, added: false, reason: coverReason},
		{name: "an allow", cover: allowCover, added: true, reason: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeStore()
			f.groupSource["g-local"] = string(principal.SourceLocal)
			mapper := fakeMapper{out: map[string][]string{"v": {"g-local"}}, err: nil}

			res, err := groupclaims.NewApplier(f, mapper, noneProtected, tc.cover).
				ApplyGroupClaims(t.Context(), testEntry(), testClaims("v"))
			if err != nil {
				t.Fatalf("ApplyGroupClaims: %v", err)
			}

			if tc.added {
				checkCoverAdded(t, f, res)
				return
			}
			checkCoverRefused(t, f, res, tc.reason)
		})
	}
}

// noneProtected answers that no group is protected.
func noneProtected(_ context.Context, _ principal.GroupReads, ids []string) (map[string]bool, error) {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = false
	}

	return out, nil
}

// checkCoverAdded checks that the applier added g-local.
func checkCoverAdded(t *testing.T, f *fakeStore, res principal.GroupClaimResult) {
	t.Helper()

	if !slices.Equal(res.Added, []string{"g-local"}) || !slices.Equal(f.added, []string{"g-local"}) {
		t.Fatalf("result = %+v, added = %v, want g-local added", res, f.added)
	}
}

// checkCoverRefused checks that the applier refused g-local with an audit
// entry that holds the reason.
func checkCoverRefused(t *testing.T, f *fakeStore, res principal.GroupClaimResult, reason string) {
	t.Helper()

	if !slices.Equal(res.Refused, []string{"g-local"}) || len(res.Added) != 0 || len(f.added) != 0 {
		t.Fatalf("result = %+v, added = %v, want g-local refused", res, f.added)
	}

	if !hasRefuseReasonPrefix(f.appended, reason) {
		t.Fatalf("entries = %+v, want the reason %q", f.appended, reason)
	}
}

// hasRefuseReasonPrefix reports whether an entry holds a reason that starts
// with prefix.
func hasRefuseReasonPrefix(entries []audit.Entry, prefix string) bool {
	for i := range entries {
		for _, c := range entries[i].Changes {
			if c.Key == "reason" && strings.HasPrefix(c.New, prefix) {
				return true
			}
		}
	}

	return false
}

// TestApplierCoverCheckAsksAsTheMember proves that the cover check asks for the
// principal of the claims by its subject, as a principal that is not an
// administrator, for the group of the add only, and runs with the reads of the
// transaction. A member that holds the group already asks nothing.
func TestApplierCoverCheckAsksAsTheMember(t *testing.T) {
	t.Parallel()

	f := newFakeStore()
	f.groupSource["g-new"] = string(principal.SourceLocal)
	f.groupSource["g-held"] = string(principal.SourceLocal)
	f.current = []groupclaims.Membership{{
		GroupID: "g-held", Source: principal.MembershipSourceLocal, SourceID: "",
		State: principal.MembershipStateActive, Pinned: false,
	}}
	mapper := fakeMapper{out: map[string][]string{"v": {"g-new", "g-held"}}, err: nil}

	var asked []string

	cover := func(_ context.Context, caller identity.Principal, groupID string) principal.MemberCheck {
		if caller.Subject != "alice" || caller.Admin || caller.Kind != identity.KindPerson {
			t.Errorf("cover check caller = %+v, want alice as a person that is not an administrator", caller)
		}

		return func(context.Context, principal.GroupReads) error {
			asked = append(asked, groupID)

			return nil
		}
	}

	applier := groupclaims.NewApplier(f, mapper, noneProtected, cover)

	_, err := applier.ApplyGroupClaims(t.Context(), testEntry(), testClaims("v"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(asked, []string{"g-new"}) {
		t.Fatalf("checks run for %v, want only g-new", asked)
	}
}

// subjectSwapStore answers another subject for the principal after the first
// read, as if the subject changed between the read before the transaction and
// the transaction.
type subjectSwapStore struct {
	*fakeStore

	reads int
}

func (s *subjectSwapStore) Principal(ctx context.Context, id string) (groupclaims.Target, error) {
	t, err := s.fakeStore.Principal(ctx, id)
	s.reads++

	if s.reads > 2 {
		t.Subject = "mallory"
	}

	return t, err
}

func (s *subjectSwapStore) InTx(_ context.Context, _ audit.Entry, fn func(groupclaims.Tx) error) error {
	return fn(s)
}

// TestApplierRefusesASubjectThatChanged proves that the applier fails closed
// when the subject of the principal in the transaction is not the subject that
// the cover checks read. It adds nothing. Remove the subject check and the test
// fails.
func TestApplierRefusesASubjectThatChanged(t *testing.T) {
	t.Parallel()

	f := newFakeStore()
	f.groupSource["g-local"] = string(principal.SourceLocal)
	store := &subjectSwapStore{fakeStore: f, reads: 0}
	mapper := fakeMapper{out: map[string][]string{"v": {"g-local"}}, err: nil}

	_, err := groupclaims.NewApplier(store, mapper, noneProtected, allowCover).
		ApplyGroupClaims(t.Context(), testEntry(), testClaims("v"))
	if !errors.Is(err, principal.ErrNotSignInTarget) {
		t.Fatalf("ApplyGroupClaims = %v, want ErrNotSignInTarget", err)
	}

	if len(f.added) != 0 {
		t.Fatalf("added = %v, want none", f.added)
	}
}
