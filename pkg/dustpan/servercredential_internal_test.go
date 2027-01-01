package dustpan

import (
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestSubjectOfTheServerCredential proves which principals the gates read as
// work of the server, and that only an exact built-in record with the
// credential of the server counts as housekeeping.
func TestSubjectOfTheServerCredential(t *testing.T) {
	t.Parallel()

	purpose := principal.HousekeepingPurposes()[0]
	builtin := principal.Principal{
		CreatedAt: time.Time{}, UpdatedAt: time.Time{}, DisabledAt: time.Time{}, ID: purpose.ID(),
		Subject: purpose.Subject(), DisplayName: purpose.Subject(), Kind: principal.KindService,
		Source: principal.SourceBuiltin, Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	lookalike := builtin
	lookalike.Source = principal.SourceLocal

	service := builtin
	service.ID, service.Subject, service.Source = "prn-ci", "ci", principal.SourceLocal

	for name, tc := range map[string]struct {
		record       principal.Principal
		kind         identity.Kind
		credential   identity.Credential
		want         gate.CredentialKind
		housekeeping bool
		err          error
	}{
		"housekeeping": {builtin, identity.KindService, identity.CredentialServer, gate.CredentialServer, true, nil},
		"housekeeping record with a token": {
			builtin, identity.KindService, identity.CredentialAccessToken, gate.CredentialAccessToken, false, nil,
		},
		"record that looks like housekeeping": {
			lookalike, identity.KindService, identity.CredentialServer, gate.CredentialServer, false, nil,
		},
		"run-as service": {service, identity.KindService, identity.CredentialServer, gate.CredentialServer, false, nil},
		"person":         {service, identity.KindPerson, identity.CredentialServer, "", false, identity.ErrDenied},
		"no kind":        {service, "", identity.CredentialServer, "", false, identity.ErrDenied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			reads := &fakePrincipalReads{record: tc.record, recordErr: nil, groups: nil, groupsErr: nil, calls: 0}

			got, err := principalSubjects{principals: reads}.Subject(
				t.Context(), gatePrincipal(tc.record.Subject, tc.kind, tc.credential),
			)
			if !errors.Is(err, tc.err) || got.Credential != tc.want || got.Housekeeping != tc.housekeeping {
				t.Fatalf("Subject() = %+v, %v, want credential %q, housekeeping %v and %v",
					got, err, tc.want, tc.housekeeping, tc.err)
			}
		})
	}
}

// TestLimitReachesTheHousekeepingOnlyByName runs the real token sweep of the
// server under two limits of the installation.
func TestLimitReachesTheHousekeepingOnlyByName(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		clause string
		want   error
	}{
		"every service": {`context.principal.kind == "service"`, nil},
		"the server":    {`context.principal.credential == "server"`, identity.ErrDenied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tokens, fixture := limitedTokens(t, `forbid (principal, action, resource) when { `+tc.clause+` };`)

			sweeper, err := housekeepingPrincipalOf("token-sweep")
			if err != nil {
				t.Fatalf("principal of the sweep: %v", err)
			}

			if _, err = tokens.SweepScheduled(t.Context(), sweeper); !errors.Is(err, tc.want) {
				t.Fatalf("sweep = %v, want %v", err, tc.want)
			}

			if tc.want != nil {
				checkSweepDenial(t, fixture, sweeper.Subject)
			}
		})
	}
}

// limitedTokens returns the token service of a server with policy as an access
// limit of the installation.
func limitedTokens(t *testing.T, policy string) (*accesstoken.Service, managerFixture) {
	t.Helper()

	f := newManagerFixture(t)
	f.siteAdministrator(t, "ada")
	f.cfg.installation, f.cfg.inventoryReader = "test", f.store

	tokens, err := newTokenService(f.cfg, f.grants)
	if err != nil {
		t.Fatalf("newTokenService = %v", err)
	}

	chain, err := limitedChain(f.cfg, f.grants.Authorizer())
	if err != nil {
		t.Fatalf("limitedChain = %v", err)
	}

	limitIdentityServices(chain.gates, f.grants, tokens)

	entry := adminEntry()
	entry.Action, entry.Object = string(identity.ActionInstallationManageGates), "installation"

	_, err = f.gates.PutAccessLimit(t.Context(), gate.AccessLimit{
		Scope: gate.InstallationScope(), ID: "machines", Version: 0,
		Policy: policy,
	}, 0, admin(), entry)
	if err != nil {
		t.Fatalf("put the limit: %v", err)
	}

	return tokens, f
}

func checkSweepDenial(t *testing.T, f managerFixture, subject string) {
	t.Helper()

	const action = string(identity.ActionServerManageTokenPolicy)
	log, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.ContainsFunc(log.Entries, func(e audit.Entry) bool {
		return e.Action == action && e.Subject == subject && e.Outcome == audit.OutcomeDenied
	}) {
		t.Fatal("no denied audit entry for the token sweep")
	}

	records, err := f.store.Records().
		ListByChange(t.Context(), audit.ServerScope, gate.ChangeRef{Kind: gate.ChangeAccess, ID: ""})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.ContainsFunc(records, func(r gate.Record) bool {
		return r.Action == action && r.Subject == subject && r.Access != nil && len(r.Access.Limits) == 1 &&
			r.Access.Limits[0].Matched
	}) {
		t.Fatal("no decision record of the access limit that refused the token sweep")
	}
}
