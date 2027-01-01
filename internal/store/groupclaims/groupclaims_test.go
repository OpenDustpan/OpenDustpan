package groupclaims_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/groupclaims"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// These tests send hostile input to one layer of the shared logic with a fake
// store, as if the layer below it had failed. The conformance suites of the
// SQL stores check the same rules through a real store.

const (
	testPerson   = "prn-person"
	testSourceID = "oidc-1"
)

// fakeStore is a groupclaims.Runner, groupclaims.Tx and
// groupclaims.MappingReads in memory. It records each write.
type fakeStore struct {
	target      groupclaims.Target
	groupSource map[string]string
	current     []groupclaims.Membership
	live        []groupclaims.Pair
	total       int
	appendErr   error
	fullSyncErr error
	fullSync    bool
	readCalls   int
	added       []string
	ended       []string
	suspended   []string
	appended    []audit.Entry
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		target: groupclaims.Target{
			Subject: "alice", Kind: principal.KindPerson, Namespace: "", BreakGlass: false, Disabled: false,
		},
		groupSource: map[string]string{},
		current:     nil,
		live:        nil,
		total:       1,
		appendErr:   nil,
		fullSyncErr: nil,
		fullSync:    false,
		readCalls:   0,
		added:       nil,
		ended:       nil,
		suspended:   nil,
		appended:    nil,
	}
}

func (f *fakeStore) Principal(context.Context, string) (groupclaims.Target, error) {
	f.readCalls++

	return f.target, nil
}

func (f *fakeStore) IsTempAdmin(context.Context, string) (bool, error) {
	f.readCalls++

	return false, nil
}

func (f *fakeStore) Mappings(
	context.Context, principal.MembershipSource, string,
) (int, []groupclaims.Pair, error) {
	f.readCalls++

	return f.total, f.live, nil
}

func (f *fakeStore) Group(_ context.Context, id string) (groupclaims.GroupInfo, bool, error) {
	source, ok := f.groupSource[id]
	if !ok {
		return groupclaims.GroupInfo{Source: "", TrustedBy: "", ClosedToIdentityProvider: false}, false, nil
	}

	return groupclaims.GroupInfo{Source: source, TrustedBy: "", ClosedToIdentityProvider: false}, true, nil
}

func (f *fakeStore) FullSync(context.Context) (bool, error) { return f.fullSync, f.fullSyncErr }

func (f *fakeStore) Memberships(context.Context, string) ([]groupclaims.Membership, error) {
	return f.current, nil
}

func (f *fakeStore) AddMember(_ context.Context, m principal.Membership) (bool, error) {
	f.added = append(f.added, m.GroupID)

	return true, nil
}

func (f *fakeStore) EndMember(_ context.Context, groupID, _ string, _ time.Time) (bool, error) {
	f.ended = append(f.ended, groupID)

	return true, nil
}

func (f *fakeStore) SuspendMember(_ context.Context, groupID, _ string, _ time.Time) (bool, error) {
	f.suspended = append(f.suspended, groupID)

	return true, nil
}

func (f *fakeStore) Append(_ context.Context, e audit.Entry) error {
	if f.appendErr != nil {
		return f.appendErr
	}

	f.appended = append(f.appended, e)

	return nil
}

// RunMemberCheck runs check with no reads: the cover checks of these tests
// read nothing.
func (f *fakeStore) RunMemberCheck(ctx context.Context, check principal.MemberCheck) error {
	return check(ctx, nil)
}

func (f *fakeStore) InTx(_ context.Context, _ audit.Entry, fn func(groupclaims.Tx) error) error {
	return fn(f)
}

// allowCover is a cover check that allows each add. The tests that use it
// cover other rules.
func allowCover(context.Context, identity.Principal, string) principal.MemberCheck {
	return func(context.Context, principal.GroupReads) error { return nil }
}

// fakeMapper is a principal.GroupMapper with a fixed answer.
type fakeMapper struct {
	out map[string][]string
	err error
}

func (m fakeMapper) MapGroups(
	context.Context, string, principal.MembershipSource, string, []string,
) (map[string][]string, error) {
	return m.out, m.err
}

func testEntry() audit.Entry {
	var e audit.Entry

	e.At = time.Date(2026, time.October, 13, 21, 9, 0, 0, time.UTC)
	e.Namespace = audit.ServerScope
	e.Subject = "sign-in"
	e.Action = "sign-in"
	e.Object = "principal:" + testPerson
	e.Channel = audit.ChannelAPI
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess

	return e
}

func testClaims(groups ...string) principal.GroupClaims {
	return principal.GroupClaims{
		SourceCheck: nil,
		PrincipalID: testPerson, Source: principal.MembershipSourceClaim, SourceID: testSourceID, Groups: groups,
		Present: true,
	}
}

// TestMapperComparesTheBytesAgain proves the mapper keeps its own byte
// comparison when the store returns a value that differs only in case, or a
// value that was not asked.
func TestMapperComparesTheBytesAgain(t *testing.T) {
	t.Parallel()

	f := newFakeStore()
	f.live = []groupclaims.Pair{{Value: "Eng", GroupID: "g1"}, {Value: "other", GroupID: "g2"}}

	got, err := groupclaims.NewMapper(f).MapGroups(
		t.Context(), testPerson, principal.MembershipSourceClaim, testSourceID, []string{"eng"},
	)
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	if len(got) != 0 {
		t.Fatalf("mapping = %v, want none for a value that differs in case or was not asked", got)
	}
}

// TestMapperBoundaryRejectsHostileValues proves the mapper refuses hostile
// input before it reads the store.
func TestMapperBoundaryRejectsHostileValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		source principal.MembershipSource
		id     string
		values []string
	}{
		{"1001 values", principal.MembershipSourceClaim, testSourceID, slices.Repeat([]string{"v"}, 1001)},
		{"257 bytes", principal.MembershipSourceClaim, testSourceID, []string{strings.Repeat("a", 257)}},
		{"NUL", principal.MembershipSourceClaim, testSourceID, []string{"a\x00b"}},
		{"CR LF", principal.MembershipSourceClaim, testSourceID, []string{"a\r\nb"}},
		{"source local", principal.MembershipSourceLocal, testSourceID, []string{"v"}},
		{"empty source ID", principal.MembershipSourceClaim, "", []string{"v"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeStore()

			_, err := groupclaims.NewMapper(f).MapGroups(t.Context(), testPerson, tt.source, tt.id, tt.values)
			if !errors.Is(err, principal.ErrInvalid) {
				t.Fatalf("MapGroups error = %v, want ErrInvalid", err)
			}

			if f.readCalls != 0 {
				t.Fatalf("store reads = %d, want none before the boundary check", f.readCalls)
			}
		})
	}
}

// TestApplierRefusesAGroupThatTheMapperReturns proves the applier checks the
// group again at the point of use.
func TestApplierRefusesAGroupThatTheMapperReturns(t *testing.T) {
	t.Parallel()

	f := newFakeStore()
	f.groupSource["g-directory"] = string(principal.SourceSCIM)
	f.groupSource["g-local"] = string(principal.SourceLocal)

	mapper := fakeMapper{out: map[string][]string{"v": {"g-unknown", "g-directory", "g-local"}}, err: nil}

	res, err := groupclaims.NewApplier(f, mapper, func(_ context.Context, _ principal.GroupReads, ids []string) (map[string]bool, error) {
		out := make(map[string]bool, len(ids))
		for _, id := range ids {
			out[id] = false
		}
		return out, nil
	}, allowCover).
		ApplyGroupClaims(t.Context(), testEntry(), testClaims("v"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Refused, []string{"g-directory", "g-unknown"}) ||
		!slices.Equal(res.Added, []string{"g-local"}) {
		t.Fatalf("result = %+v, want two refused groups and the local group added", res)
	}

	if !slices.Equal(f.added, []string{"g-local"}) {
		t.Fatalf("added = %v, want only the local group", f.added)
	}
}

// errCheckFailed is the error of a failed protected-groups check.
var errCheckFailed = errors.New("check failed")

// hasRefuseReason reports whether an entry holds the reason.
func hasRefuseReason(entries []audit.Entry, reason string) bool {
	for i := range entries {
		for _, c := range entries[i].Changes {
			if c.Key == "reason" && c.New == reason {
				return true
			}
		}
	}

	return false
}

// TestApplierProtectedCheckFailsClosed proves that each failure of the
// protected check refuses the add with the check-failed reason. It covers the
// default check, an error that comes with a "not protected" answer, and an
// answer that misses the group.
func TestApplierProtectedCheckFailsClosed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		check groupclaims.ProtectedGroups
	}{
		{"no check", nil},
		{
			"error with a not-protected answer",
			func(context.Context, principal.GroupReads, []string) (map[string]bool, error) {
				return map[string]bool{"g-local": false}, errCheckFailed
			},
		},
		{"empty answer", func(context.Context, principal.GroupReads, []string) (map[string]bool, error) {
			return map[string]bool{}, nil
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeStore()
			f.groupSource["g-local"] = string(principal.SourceLocal)
			mapper := fakeMapper{out: map[string][]string{"v": {"g-local"}}, err: nil}

			res, err := groupclaims.NewApplier(f, mapper, tc.check, allowCover).
				ApplyGroupClaims(t.Context(), testEntry(), testClaims("v"))
			if err != nil {
				t.Fatalf("ApplyGroupClaims: %v", err)
			}

			if !slices.Equal(res.Refused, []string{"g-local"}) || len(res.Added) != 0 || len(f.added) != 0 {
				t.Fatalf("result = %+v, added = %v, want g-local refused", res, f.added)
			}

			if !hasRefuseReason(f.appended, "the group is protected (the protection check failed)") {
				t.Fatalf("entries = %+v, want the check-failed reason", f.appended)
			}
		})
	}
}

// TestApplierEndsOnlyItsOwnMemberships proves the removal loop checks the
// source and the source ID of each row, and the pin, when the store returns
// every membership of the principal.
func TestApplierEndsOnlyItsOwnMemberships(t *testing.T) {
	t.Parallel()

	f := newFakeStore()
	f.current = []groupclaims.Membership{
		{
			GroupID: "g-other-id", Source: principal.MembershipSourceClaim, SourceID: "oidc-2",
			State: principal.MembershipStateActive, Pinned: false,
		},
		{
			GroupID: "g-local", Source: principal.MembershipSourceLocal, SourceID: "",
			State: principal.MembershipStateActive, Pinned: false,
		},
		{
			GroupID: "g-scim", Source: principal.MembershipSourceSCIM, SourceID: testSourceID,
			State: principal.MembershipStateActive, Pinned: false,
		},
		{
			GroupID: "g-pinned", Source: principal.MembershipSourceClaim, SourceID: testSourceID,
			State: principal.MembershipStateActive, Pinned: true,
		},
		{
			GroupID: "g-own", Source: principal.MembershipSourceClaim, SourceID: testSourceID,
			State: principal.MembershipStateActive, Pinned: false,
		},
	}

	mapper := fakeMapper{out: map[string][]string{}, err: nil}

	res, err := groupclaims.NewApplier(f, mapper, notProtected, allowCover).
		ApplyGroupClaims(t.Context(), testEntry(), testClaims())
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(f.ended, []string{"g-own"}) || !slices.Equal(res.Removed, []string{"g-own"}) {
		t.Fatalf("ended = %v, removed = %v, want only g-own", f.ended, res.Removed)
	}
}

// endRefusingStore is a fakeStore whose EndMember refuses the end of the last
// site administrator.
type endRefusingStore struct {
	*fakeStore
}

func (s endRefusingStore) EndMember(context.Context, string, string, time.Time) (bool, error) {
	return false, access.ErrLastSiteAdministrator
}

func (s endRefusingStore) InTx(_ context.Context, _ audit.Entry, fn func(groupclaims.Tx) error) error {
	return fn(s)
}

// TestApplierKeepsAMembershipThatTheStoreWillNotEnd proves a refused end is a
// refusal with a denied entry, and that the call carries on.
func TestApplierKeepsAMembershipThatTheStoreWillNotEnd(t *testing.T) {
	t.Parallel()

	f := newFakeStore()
	f.current = []groupclaims.Membership{
		{
			GroupID: "g-admin", Source: principal.MembershipSourceClaim, SourceID: testSourceID,
			State: principal.MembershipStateActive, Pinned: false,
		},
	}

	store := endRefusingStore{fakeStore: f}
	mapper := fakeMapper{out: map[string][]string{}, err: nil}

	res, err := groupclaims.NewApplier(store, mapper, notProtected, allowCover).
		ApplyGroupClaims(t.Context(), testEntry(), testClaims())
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if len(res.Removed) != 0 || !slices.Equal(res.Refused, []string{"g-admin"}) {
		t.Fatalf("result = %+v, want the group refused and not removed", res)
	}

	if len(f.appended) != 1 || f.appended[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries = %+v, want one denied entry", f.appended)
	}
}

// TestApplierChecksThePrincipalAgainInTheTransaction proves a principal that
// is disabled between the first read and the transaction gets no membership.
func TestApplierChecksThePrincipalAgainInTheTransaction(t *testing.T) {
	t.Parallel()

	outside := newFakeStore()
	inside := newFakeStore()
	inside.target.Disabled = true
	inside.groupSource["g1"] = string(principal.SourceLocal)

	runner := splitRunner{Reads: outside, tx: inside}
	mapper := fakeMapper{out: map[string][]string{"v": {"g1"}}, err: nil}

	_, err := groupclaims.NewApplier(runner, mapper, notProtected, allowCover).
		ApplyGroupClaims(t.Context(), testEntry(), testClaims("v"))
	if !errors.Is(err, principal.ErrDisabled) {
		t.Fatalf("ApplyGroupClaims error = %v, want ErrDisabled", err)
	}

	if len(inside.added) != 0 {
		t.Fatalf("added = %v, want none", inside.added)
	}
}

// splitRunner reads outside a transaction with one store and runs the
// transaction on another.
type splitRunner struct {
	groupclaims.Reads

	tx *fakeStore
}

func (s splitRunner) InTx(_ context.Context, _ audit.Entry, fn func(groupclaims.Tx) error) error {
	return fn(s.tx)
}

// TestApplierReturnsAnAuditFailure proves a failed audit append is an error,
// so the runner rolls the transaction back.
func TestApplierReturnsAnAuditFailure(t *testing.T) {
	t.Parallel()

	f := newFakeStore()
	f.appendErr = namespace.ErrUnavailable
	f.groupSource["g1"] = string(principal.SourceLocal)

	mapper := fakeMapper{out: map[string][]string{"v": {"g1"}}, err: nil}

	_, err := groupclaims.NewApplier(f, mapper, notProtected, allowCover).
		ApplyGroupClaims(t.Context(), testEntry(), testClaims("v"))
	if !errors.Is(err, namespace.ErrUnavailable) {
		t.Fatalf("ApplyGroupClaims error = %v, want the error of the audit append", err)
	}
}

// notProtected answers false for each group of ids: no group is protected.
func notProtected(_ context.Context, _ principal.GroupReads, ids []string) (map[string]bool, error) {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = false
	}

	return out, nil
}

// errCheckDown is the error of a protected check that fails.
var errCheckDown = errors.New("protected check is down")

// TestApplierSuspendsARemovalFromAProtectedGroup sends the applier a removal
// of a membership in a group that is protected, or whose check cannot answer,
// as if every other layer had failed. Each case suspends the membership, ends
// none and writes one suspend entry. A group that is not protected ends.
func TestApplierSuspendsARemovalFromAProtectedGroup(t *testing.T) {
	t.Parallel()

	const (
		isProtected = "the group is protected"
		checkFailed = "the group is protected (the protection check failed)"
	)

	cases := []struct {
		name      string
		protected groupclaims.ProtectedGroups
		reason    string
	}{
		{"a protected group", func(context.Context, principal.GroupReads, []string) (map[string]bool, error) {
			return map[string]bool{"g-own": true}, nil
		}, isProtected},
		{"a check that fails", func(context.Context, principal.GroupReads, []string) (map[string]bool, error) {
			return nil, errCheckDown
		}, checkFailed},
		{
			"a check that fails with an answer",
			func(context.Context, principal.GroupReads, []string) (map[string]bool, error) {
				return map[string]bool{"g-own": true}, errCheckDown
			},
			checkFailed,
		},
		{
			"a check that fails with an answer of false",
			func(context.Context, principal.GroupReads, []string) (map[string]bool, error) {
				return map[string]bool{"g-own": false}, errCheckDown
			},
			checkFailed,
		},
		{
			"a check with no answer for the group",
			func(context.Context, principal.GroupReads, []string) (map[string]bool, error) {
				return map[string]bool{"g-other": false}, nil
			},
			checkFailed,
		},
		{"no check", nil, checkFailed},
		{"a group that is not protected", notProtected, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeStore()
			f.current = []groupclaims.Membership{{
				GroupID: "g-own", Source: principal.MembershipSourceClaim, SourceID: testSourceID,
				State: principal.MembershipStateActive, Pinned: false,
			}}

			mapper := fakeMapper{out: map[string][]string{}, err: nil}

			res, err := groupclaims.NewApplier(f, mapper, tc.protected, allowCover).
				ApplyGroupClaims(t.Context(), testEntry(), testClaims())
			if err != nil {
				t.Fatalf("ApplyGroupClaims: %v", err)
			}

			if tc.reason == "" {
				checkEffect(t, f.appended, res.Removed, [2][]string{f.ended, f.suspended},
					principal.AuditActionClaimRemove)

				return
			}

			checkEffect(t, f.appended, res.Suspended, [2][]string{f.suspended, f.ended},
				principal.AuditActionClaimSuspend)
			checkSuspendReason(t, f.appended, tc.reason)
		})
	}
}

// checkSuspendReason checks that the one suspension entry of appended names
// the reason want.
func checkSuspendReason(t *testing.T, appended []audit.Entry, want string) {
	t.Helper()

	for i := range appended {
		if appended[i].Action != principal.AuditActionClaimSuspend {
			continue
		}

		for _, c := range appended[i].Changes {
			if c.Key == "reason" && c.New == want {
				return
			}
		}

		t.Fatalf("suspension entry changes = %+v, want the reason %q", appended[i].Changes, want)
	}

	t.Fatal("no suspension entry")
}

// TestApplierLeavesASuspendedMembership proves that the claims never end or
// suspend again a membership that is suspended, also when they no longer name
// its group.
func TestApplierLeavesASuspendedMembership(t *testing.T) {
	t.Parallel()

	f := newFakeStore()
	f.current = []groupclaims.Membership{{
		GroupID: "g-own", Source: principal.MembershipSourceClaim, SourceID: testSourceID,
		State: principal.MembershipStateSuspended, Pinned: false,
	}}

	mapper := fakeMapper{out: map[string][]string{}, err: nil}

	res, err := groupclaims.NewApplier(f, mapper, notProtected, allowCover).
		ApplyGroupClaims(t.Context(), testEntry(), testClaims())
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if len(f.ended) != 0 || len(f.suspended) != 0 || len(res.Removed) != 0 || len(res.Suspended) != 0 ||
		len(f.appended) != 0 {
		t.Fatalf("ended %v, suspended %v, result %+v, entries %d, want no change", f.ended, f.suspended, res,
			len(f.appended))
	}
}

// suspendRefusingStore is a fakeStore whose SuspendMember refuses the
// suspension of the last site administrator.
type suspendRefusingStore struct {
	*fakeStore
}

func (s suspendRefusingStore) SuspendMember(context.Context, string, string, time.Time) (bool, error) {
	return false, access.ErrLastSiteAdministrator
}

func (s suspendRefusingStore) InTx(_ context.Context, _ audit.Entry, fn func(groupclaims.Tx) error) error {
	return fn(s)
}

// TestApplierKeepsAMembershipThatTheStoreWillNotSuspend proves that a refused
// suspension is a refusal with a denied entry.
func TestApplierKeepsAMembershipThatTheStoreWillNotSuspend(t *testing.T) {
	t.Parallel()

	f := newFakeStore()
	f.current = []groupclaims.Membership{{
		GroupID: "g-admin", Source: principal.MembershipSourceClaim, SourceID: testSourceID,
		State: principal.MembershipStateActive, Pinned: false,
	}}

	store := suspendRefusingStore{fakeStore: f}
	mapper := fakeMapper{out: map[string][]string{}, err: nil}

	res, err := groupclaims.NewApplier(store, mapper, nil, allowCover).
		ApplyGroupClaims(t.Context(), testEntry(), testClaims())
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if len(res.Suspended) != 0 || !slices.Equal(res.Refused, []string{"g-admin"}) {
		t.Fatalf("result = %+v, want the group refused and not suspended", res)
	}

	if len(f.appended) != 1 || f.appended[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries = %+v, want one denied entry", f.appended)
	}
}

// checkEffect fails unless the call listed g-own in listed, changed it in
// changed[0], changed nothing in changed[1], and wrote one audit entry of
// action.
func checkEffect(t *testing.T, appended []audit.Entry, listed []string, changed [2][]string, action string) {
	t.Helper()

	want, got, other := []string{"g-own"}, changed[0], changed[1]

	if !slices.Equal(got, want) || len(other) != 0 || !slices.Equal(listed, want) {
		t.Fatalf("changed %v, other %v, listed %v, want only g-own for %s", got, other, listed, action)
	}

	if len(appended) != 1 || appended[0].Action != action || appended[0].Object != "group:g-own" {
		t.Fatalf("entries = %+v, want one %s entry for g-own", appended, action)
	}
}

// errFullSyncRead is the error of a failed read of the full sync setting.
var errFullSyncRead = errors.New("full sync read failed")

// TestApplierFailsClosedOnTheFullSyncRead proves that a failed read of the full
// sync setting changes no membership, also when the read answers true.
func TestApplierFailsClosedOnTheFullSyncRead(t *testing.T) {
	t.Parallel()

	f := newFakeStore()
	f.groupSource["g-new"] = string(principal.SourceLocal)
	f.current = []groupclaims.Membership{{
		GroupID: "g-old", Source: principal.MembershipSourceClaim, SourceID: testSourceID,
		State: principal.MembershipStateActive, Pinned: false,
	}}
	f.fullSync, f.fullSyncErr = true, errFullSyncRead

	mapper := fakeMapper{out: map[string][]string{"v": {"g-new"}}, err: nil}

	_, err := groupclaims.NewApplier(f, mapper, nil, allowCover).ApplyGroupClaims(
		t.Context(), testEntry(), testClaims("v"),
	)
	if !errors.Is(err, errFullSyncRead) {
		t.Fatalf("err = %v, want the read error", err)
	}

	if len(f.added)+len(f.ended)+len(f.suspended) != 0 {
		t.Fatalf("added %v, ended %v, suspended %v, want no change", f.added, f.ended, f.suspended)
	}
}
