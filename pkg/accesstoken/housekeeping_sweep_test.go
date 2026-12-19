package accesstoken_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// tokenSweepSubject is the subject of the housekeeping principal of the
// token sweep.
const tokenSweepSubject = "housekeeping:token-sweep"

// errGrantStoreDown is the failure of an authorizer that cannot decide.
var errGrantStoreDown = errors.New("grant store down")

// sweepAuthorizer answers err for each question, and counts the questions.
type sweepAuthorizer struct {
	err   error
	asked *int
}

// Authorize implements identity.Authorizer.
func (a sweepAuthorizer) Authorize(
	_ context.Context,
	p identity.Principal,
	act identity.Action,
	o identity.Object,
) error {
	*a.asked++

	if p.Subject != tokenSweepSubject || act != identity.ActionServerManageTokenPolicy || o != identity.ServerObject() {
		return identity.ErrDenied
	}

	return a.err
}

// ListObjects implements identity.Authorizer.
func (sweepAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// tokenSweeper returns the housekeeping principal of the token sweep, with
// the subject subject.
func tokenSweeper(subject string) identity.Principal {
	return identity.Principal{
		Subject: subject, DisplayName: subject, Admin: false, TokenID: "",
		TokenExpiresAt: time.Time{}, TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Kind: identity.KindService, Credential: "", JobID: "",
	}
}

// sweepServiceWith returns a token service over the store of f with the
// Authorizer authz.
func sweepServiceWith(t *testing.T, f *fixture, authz identity.Authorizer) *accesstoken.Service {
	t.Helper()

	svc, err := accesstoken.NewService(accesstoken.Config{
		Makers:     nil,
		TempAdmins: nil,
		Store:      f.store, Principals: f.store, Audit: f.store, Guard: noStepGuard(t), Authorizer: authz,
		Reach: access.ReachConfig{
			Settings: nil,
			Grants:   nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil,
			Now: nil,
		},
		Logger: nil, Now: f.clock.Now, NewID: nil,
	})
	if err != nil {
		t.Fatalf("token service: %v", err)
	}

	return svc
}

// tokenPolicyEntries returns the entries of the action
// server:manage-token-policy in the scope @server.
func tokenPolicyEntries(t *testing.T, f *fixture) []audit.Entry {
	t.Helper()

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list @server entries: %v", err)
	}

	out := make([]audit.Entry, 0, len(listing.Entries))

	for i := range listing.Entries {
		if listing.Entries[i].Action == string(identity.ActionServerManageTokenPolicy) {
			out = append(out, listing.Entries[i])
		}
	}

	return out
}

type scheduledSweepCase struct {
	name     string
	subject  string
	authz    func(asked *int) identity.Authorizer
	wantErr  error
	disabled bool
	// denial is the start of the reason of the one denied entry, or "" when
	// the run writes no denied entry.
	denial string
}

// TestScheduledTokenSweepAuthorizes proves that the scheduled token sweep
// acts only through a stored grant of its housekeeping principal: an allow
// disables the inactive token with an entry that names the principal; a
// denial, an authorizer that cannot decide and a missing authorizer change
// nothing and write one denied entry; a principal with no subject is refused
// before any question.
func TestScheduledTokenSweepAuthorizes(t *testing.T) {
	t.Parallel()

	allow := func(asked *int) identity.Authorizer { return sweepAuthorizer{err: nil, asked: asked} }
	deny := func(asked *int) identity.Authorizer { return sweepAuthorizer{err: identity.ErrDenied, asked: asked} }
	broken := func(asked *int) identity.Authorizer {
		return sweepAuthorizer{err: errGrantStoreDown, asked: asked}
	}
	none := func(*int) identity.Authorizer { return nil }

	tests := []scheduledSweepCase{
		{name: "allowed", subject: tokenSweepSubject, authz: allow, wantErr: nil, disabled: true, denial: ""},
		{
			name: "revoked grant", subject: tokenSweepSubject, authz: deny, wantErr: identity.ErrDenied,
			disabled: false, denial: "denied: housekeeping:token-sweep may not server:manage-token-policy",
		},
		{
			name: "authorizer fails", subject: tokenSweepSubject, authz: broken, wantErr: identity.ErrDenied,
			disabled: false, denial: "denied: the authorizer could not decide",
		},
		{
			name: "no authorizer", subject: tokenSweepSubject, authz: none, wantErr: identity.ErrDenied,
			disabled: false, denial: "denied: housekeeping:token-sweep may not",
		},
		{
			name: "another principal", subject: "housekeeping:artifact-sweep", authz: allow,
			wantErr: identity.ErrDenied, disabled: false, denial: "denied: housekeeping:artifact-sweep may not",
		},
		{
			name: "no subject", subject: "", authz: allow, wantErr: accesstoken.ErrNoSweepPrincipal,
			disabled: false, denial: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkScheduledSweep(t, tc)
		})
	}
}

func checkScheduledSweep(t *testing.T, tc scheduledSweepCase) {
	t.Helper()

	f := newFixtureAt(t, nil, sweepStart())
	ctx := t.Context()

	change := accesstoken.PolicyChange{
		MaxLifetime: nil, Inactivity: nil, DisableTokens: new(true), DisableAccounts: new(false),
		DisableBreakGlass: nil, ExchangeLifetime: nil,
	}
	if _, err := f.svc.SetPolicy(ctx, caller(), change); err != nil {
		t.Fatalf("set policy: %v", err)
	}

	tok, _ := f.createLong(t, f.service, "deploy")
	before := len(tokenPolicyEntries(t, &f))

	asked := 0
	svc := sweepServiceWith(t, &f, tc.authz(&asked))

	res, err := svc.SweepScheduled(ctx, tokenSweeper(tc.subject))
	if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
		t.Fatalf("sweep error = %v, want %v", err, tc.wantErr)
	}

	got, err := f.store.GetToken(ctx, tok.ID)
	if err != nil {
		t.Fatalf("get token: %v", err)
	}

	if got.DisabledAt.IsZero() == tc.disabled || (len(res.Tokens) == 1) != tc.disabled {
		t.Fatalf("token disabled = %v (result %d), want %v", !got.DisabledAt.IsZero(), len(res.Tokens), tc.disabled)
	}

	added := tokenPolicyEntries(t, &f)[:len(tokenPolicyEntries(t, &f))-before]
	checkSweepEntries(t, tc, added)
}

// checkSweepEntries checks the entries that one scheduled sweep added,
// newest first.
func checkSweepEntries(t *testing.T, tc scheduledSweepCase, added []audit.Entry) {
	t.Helper()

	switch {
	case tc.denial != "":
		if !oneEntry(added, tc.subject, audit.OutcomeDenied, tc.denial) {
			t.Fatalf("entries = %+v, want one denied entry of %s with reason %q", added, tc.subject, tc.denial)
		}
	case tc.disabled:
		if !oneEntry(added, tokenSweepSubject, audit.OutcomeSuccess, "") {
			t.Fatalf("entries = %+v, want one success entry of %s", added, tokenSweepSubject)
		}
	default:
		if len(added) != 0 {
			t.Fatalf("entries = %+v, want none", added)
		}
	}
}

// oneEntry reports whether added holds one entry of a service principal
// with the subject, the outcome and a reason that starts with reason.
func oneEntry(added []audit.Entry, subject string, outcome audit.Outcome, reason string) bool {
	return len(added) == 1 && added[0].Subject == subject && added[0].Outcome == outcome &&
		added[0].PrincipalKind == audit.PrincipalKindService && strings.HasPrefix(added[0].Reason, reason)
}
