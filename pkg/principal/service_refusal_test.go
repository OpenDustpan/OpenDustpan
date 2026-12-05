package principal_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// wantDenied fails unless the log holds exactly one denied entry, on object,
// with the cause.
func wantDenied(t *testing.T, f refusalFixture, name, object, cause string) {
	t.Helper()

	got := deniedEntries(t, f.store)
	if len(got) != 1 {
		t.Fatalf("%s: denied entries = %d, want 1", name, len(got))
	}

	e := got[0]
	if e.Object != object || e.Subject != "admin" {
		t.Fatalf("%s: denied entry = %+v, want the object %q", name, e, object)
	}

	if len(e.Changes) != 1 || e.Changes[0].Key != "cause" || e.Changes[0].New != cause {
		t.Fatalf("%s: denied entry changes = %+v, want the cause %q", name, e.Changes, cause)
	}
}

// TestCreatePrincipalWritesADeniedEntryForEachRefusal proves that the service
// writes one denied entry when it refuses the kind agent, and when Validate
// refuses the reserved subject dusty.
func TestCreatePrincipalWritesADeniedEntryForEachRefusal(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		in    principal.Input
		cause string
		want  error
	}{
		{
			name:  "the kind agent",
			in:    principal.Input{Subject: "new-agent", DisplayName: "", Kind: principal.KindAgent},
			cause: "the kind agent comes from the model connect request",
			want:  principal.ErrInvalid,
		},
		{
			name:  "the reserved subject dusty",
			in:    principal.Input{Subject: principal.AgentSubject, DisplayName: "", Kind: principal.KindPerson},
			cause: "the principal record is not valid",
			want:  principal.ErrAgentSubjectReserved,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRefusalFixture(t)

			if _, err := f.svc.CreatePrincipal(t.Context(), testEntry(), tc.in); !errors.Is(err, tc.want) {
				t.Fatalf("CreatePrincipal of %s = %v, want %v", tc.name, err, tc.want)
			}

			wantDenied(t, f, tc.name, "principals", tc.cause)
		})
	}
}

// hostileRowStore answers each principal read with row: a stored record that
// another version or a bad restore wrote.
type hostileRowStore struct {
	*sqlite.Store

	row principal.Principal
}

func (s hostileRowStore) GetPrincipal(context.Context, string) (principal.Principal, error) {
	return s.row, nil
}

// TestUpdatePrincipalWritesADeniedEntryForAStoredAgentThatIsNotValid proves
// that UpdatePrincipal sends a stored row through Validate, and writes one
// denied entry when Validate refuses an agent with another subject or with a
// source other than local.
func TestUpdatePrincipalWritesADeniedEntryForAStoredAgentThatIsNotValid(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		subject string
		source  principal.Source
	}{
		{name: "an agent with another subject", subject: "not-dusty", source: principal.SourceLocal},
		{name: "an agent from a sign-in method", subject: principal.AgentSubject, source: principal.SourceOIDC},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRefusalFixture(t)
			at := time.UnixMilli(1).UTC()
			row := principal.Principal{
				CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-hostile",
				Subject: tc.subject, DisplayName: tc.subject, Kind: principal.KindAgent,
				Source: tc.source, Namespace: "", GroupCount: 0, BreakGlass: false,
			}

			svc, err := principal.NewService(principal.Config{
				TempAdmins: nil, Store: hostileRowStore{Store: f.store, row: row},
				Guard: principal.AdminOnlyGuard{}, Namespaces: nil, Tokens: nil, GroupReach: nil,
				Now: nil, NewID: nil,
			})
			if err != nil {
				t.Fatalf("service: %v", err)
			}

			name := "renamed"

			_, err = svc.UpdatePrincipal(
				t.Context(),
				testEntry(),
				adminCaller(),
				row.ID,
				principal.Change{DisplayName: &name},
			)
			if !errors.Is(err, principal.ErrInvalid) {
				t.Fatalf("UpdatePrincipal of %s = %v, want ErrInvalid", tc.name, err)
			}

			wantDenied(t, f, tc.name, principal.Ref(row.ID), "the principal record is not valid")
		})
	}
}

// TestAddMemberWritesADeniedEntryForAnAgent proves that AddMember refuses an
// agent and writes one denied entry on the membership.
func TestAddMemberWritesADeniedEntryForAnAgent(t *testing.T) {
	t.Parallel()

	f := newRefusalFixture(t)

	dusty, err := f.svc.CreateAgent(t.Context(), testEntry(), principal.AgentInput{
		Subject: "dusty", Sponsors: []string{f.person.ID}, FallbackGroup: "", Creator: f.person.ID,
	})
	if err != nil {
		t.Fatalf("create the agent: %v", err)
	}

	group, err := f.svc.CreateGroup(t.Context(), testEntry(), principal.GroupInput{Name: "ops", Description: ""})
	if err != nil {
		t.Fatalf("create the group: %v", err)
	}

	caller := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject: "admin", DisplayName: "", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
		Kind: "", Credential: "", JobID: "",
	}

	_, err = f.svc.AddMember(t.Context(), testEntry(), caller, group.ID, dusty.ID)
	if !errors.Is(err, principal.ErrInvalid) {
		t.Fatalf("AddMember of the agent = %v, want ErrInvalid", err)
	}

	wantDenied(t, f, "the agent member", principal.MemberRef(group.ID, dusty.ID), "the kind agent holds no membership")
}
