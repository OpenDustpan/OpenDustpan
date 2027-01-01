package signinsvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// recordingApplier counts the calls of ApplyGroupClaims.
type recordingApplier struct {
	calls int
}

func (r *recordingApplier) ApplyGroupClaims(
	context.Context, audit.Entry, principal.GroupClaims,
) (principal.GroupClaimResult, error) {
	r.calls++

	var none principal.GroupClaimResult

	return none, nil
}

// TestMembershipSourceOf proves the source of the memberships that the group
// values of each method kind change: ldap for an LDAP directory, claim for
// each other method that sends group values, and none for a local method, an
// empty kind and an unknown kind.
func TestMembershipSourceOf(t *testing.T) {
	t.Parallel()

	cases := []struct {
		kind session.MethodKind
		want principal.MembershipSource
		ok   bool
	}{
		{session.MethodLDAP, principal.MembershipSourceLDAP, true},
		{session.MethodOIDC, principal.MembershipSourceClaim, true},
		{session.MethodOAuth, principal.MembershipSourceClaim, true},
		{session.MethodSAML, principal.MembershipSourceClaim, true},
		{session.MethodCAS, principal.MembershipSourceClaim, true},
		{session.MethodHeader, principal.MembershipSourceClaim, true},
		{session.MethodLocalPassword, "", false},
		{session.MethodPasskey, "", false},
		{"", "", false},
		{"LDAP", "", false},
		{"ldap ", "", false},
		{"scim", "", false},
	}

	for _, tc := range cases {
		got, ok := membershipSourceOf(tc.kind)
		if got != tc.want || ok != tc.ok {
			t.Errorf("membershipSourceOf(%q) = %q, %t, want %q, %t", tc.kind, got, ok, tc.want, tc.ok)
		}
	}
}

// TestApplyGroupsRefusesAKindWithNoSource sends group values of a provider
// whose kind has no membership source straight to applyGroups, as if the
// check of the provider kind had failed. The call answers
// ErrNoMembershipSource and the applier is never called.
func TestApplyGroupsRefusesAKindWithNoSource(t *testing.T) {
	t.Parallel()

	for _, kind := range []session.MethodKind{session.MethodLocalPassword, session.MethodPasskey, "", "bogus"} {
		applier := &recordingApplier{calls: 0}

		var cfg Config
		cfg.Groups = applier

		s := &Service{cfg: cfg}

		var a session.Assertion
		a.GroupsPresent, a.Groups = true, []string{"admins"}

		var e audit.Entry

		_, err := s.applyGroups(
			t.Context(),
			e,
			&Provider{AddressSetting: "", ID: "corp", Kind: kind, AutoCreate: false, Stored: nil},
			&a,
			"prn-1",
		)
		if !errors.Is(err, ErrNoMembershipSource) || applier.calls != 0 {
			t.Errorf("applyGroups with kind %q = %v and %d calls, want ErrNoMembershipSource and no call",
				kind, err, applier.calls)
		}
	}
}

// recordingAudit keeps each entry that the service writes.
type recordingAudit struct {
	entries []audit.Entry
}

func (r *recordingAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	r.entries = append(r.entries, e)

	return e, nil
}

// fixedClock is a Sessions port that only tells the time.
type fixedClock struct{}

func (fixedClock) Start(context.Context, audit.Entry, session.Start) (session.Session, session.Secret, error) {
	var (
		none   session.Session
		secret session.Secret
	)

	return none, secret, errNotUsed
}

func (fixedClock) Now() time.Time { return time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC) }

var (
	errNotUsed      = errors.New("not used")
	errApplierDown  = errors.New("applier down")
	errNoSourceCase = fmt.Errorf("%w: kind %q of provider %q", ErrNoMembershipSource, "", "corp")
)

// TestGroupsFailedAuditsANoSourceRefusal gives the error handler of step 5 a
// provider with no membership source, as if the check of the provider kind
// and the check of applyGroups had failed to stop it. The sign-in is refused
// with the reason of the provider kind, and the refusal has an audit entry.
// Any other error passes through with no entry.
func TestGroupsFailedAuditsANoSourceRefusal(t *testing.T) {
	t.Parallel()

	rec := &recordingAudit{entries: nil}

	var cfg Config
	cfg.Audit, cfg.Sessions, cfg.Logger = rec, fixedClock{}, slog.New(slog.DiscardHandler)

	s := &Service{cfg: cfg}

	var req Request
	req.Provider = Provider{AddressSetting: "", ID: "corp", Kind: "", AutoCreate: false, Stored: nil}

	err := s.groupsFailed(t.Context(), &req, "alice", errNoSourceCase)

	refused, ok := errors.AsType[*RefusedError](err)
	if !ok || refused.Reason != ReasonProviderKind || !errors.Is(err, ErrNoMembershipSource) {
		t.Fatalf("groupsFailed = %v, want a refusal with the reason of the provider kind", err)
	}

	if len(rec.entries) != 1 || rec.entries[0].Outcome != audit.OutcomeFailure ||
		rec.entries[0].Object != "sign-in-provider:corp" {
		t.Fatalf("audit entries = %+v, want one failure entry of the provider", rec.entries)
	}

	if err := s.groupsFailed(t.Context(), &req, "alice", errApplierDown); !errors.Is(err, errApplierDown) ||
		IsRefusal(err) || len(rec.entries) != 1 {
		t.Fatalf("groupsFailed of another error = %v, want the error as it is and no entry", err)
	}
}

// TestRefusalNamesNoReservedSubject gives the audit write a refusal of a
// provider with a reserved ID, as if each check of the ID had failed to stop
// it. The entry names the provider, and never a principal of the server.
func TestRefusalNamesNoReservedSubject(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		cause error
		id    string
	}{
		{id: "housekeeping", cause: nil},
		{id: "namespace-principal", cause: nil},
		{id: "identity-provider", cause: nil},
		{id: "scim-token", cause: nil},
		{id: "sign-in", cause: nil},
		{id: "system", cause: nil},
		{id: "token", cause: nil},
		{id: session.DevProviderID, cause: nil},
		{id: session.LocalProviderID, cause: nil},
		{id: "corp", cause: fmt.Errorf("sign in: %w", principal.ErrReservedSubject)},
	} {
		rec := &recordingAudit{entries: nil}

		var cfg Config
		cfg.Audit, cfg.Sessions, cfg.Logger = rec, fixedClock{}, slog.New(slog.DiscardHandler)

		s := &Service{cfg: cfg}

		var req Request
		req.Provider = Provider{AddressSetting: "", ID: tc.id, Kind: session.MethodOIDC, AutoCreate: false, Stored: nil}

		s.record(t.Context(), &req, &refusal{
			cause: tc.cause, reason: ReasonSubject, idpSubject: "token-sweep", answer: AnswerRefused,
		})

		if len(rec.entries) != 1 || rec.entries[0].Subject != "sign-in:"+tc.id {
			t.Errorf("entries of the provider %q = %+v, want one with the subject of the route", tc.id, rec.entries)
		}
	}
}
