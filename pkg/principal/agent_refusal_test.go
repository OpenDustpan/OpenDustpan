package principal_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// refusalFixture is a service over a SQLite store with one person and one
// service principal, so a refusal of the store can be reached.
type refusalFixture struct {
	store   *sqlite.Store
	svc     *principal.Service
	person  principal.Principal
	service principal.Principal
}

func newRefusalFixture(t *testing.T) refusalFixture {
	t.Helper()

	st := openStore(t)

	svc, err := principal.NewService(principal.Config{
		TempAdmins: nil,
		Store:      st,
		Guard:      principal.AdminOnlyGuard{},
		Namespaces: nil,
		Tokens:     nil,
		GroupReach: nil,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	person, err := svc.CreatePrincipal(t.Context(), testEntry(), principal.Input{
		Subject: "sponsor@example.com", DisplayName: "", Kind: principal.KindPerson,
	})
	if err != nil {
		t.Fatalf("create the person: %v", err)
	}

	service, err := svc.CreatePrincipal(t.Context(), testEntry(), principal.Input{
		Subject: "svc-refusal", DisplayName: "", Kind: principal.KindService,
	})
	if err != nil {
		t.Fatalf("create the service principal: %v", err)
	}

	return refusalFixture{store: st, svc: svc, person: person, service: service}
}

// deniedEntries returns the entries of the outcome denied in the scope @server.
func deniedEntries(t *testing.T, st *sqlite.Store) []audit.Entry {
	t.Helper()

	listing, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	var denied []audit.Entry

	for i := range listing.Entries {
		if listing.Entries[i].Outcome == audit.OutcomeDenied {
			denied = append(denied, listing.Entries[i])
		}
	}

	return denied
}

// wantOneDeniedEntry fails unless the log holds exactly one denied entry, of
// the action of testEntry, with the cause.
func wantOneDeniedEntry(t *testing.T, st *sqlite.Store, name, cause string) {
	t.Helper()

	got := deniedEntries(t, st)
	if len(got) != 1 {
		t.Fatalf("%s: denied entries = %d, want 1", name, len(got))
	}

	e := got[0]
	if e.Action != testEntry().Action || e.Subject != "admin" || e.Object != "agent:dusty" {
		t.Fatalf("%s: denied entry = %+v, want the action, the subject and the object of the refusal", name, e)
	}

	if len(e.Changes) != 1 || e.Changes[0].Key != "cause" || e.Changes[0].New != cause {
		t.Fatalf("%s: denied entry changes = %+v, want the cause %q", name, e.Changes, cause)
	}
}

// TestCreateAgentAuditsEachHostileInput proves that CreateAgent writes one
// denied entry for each input that ValidateAgentRecord refuses: a sponsor
// list, a creator, a fallback group that is not a group ID, and a subject
// other than dusty.
func TestCreateAgentAuditsEachHostileInput(t *testing.T) {
	t.Parallel()

	six := []string{"prn-a", "prn-b", "prn-c", "prn-d", "prn-e", "prn-f"}

	cases := []struct {
		name string
		in   principal.AgentInput
	}{
		{name: "no sponsor", in: principal.AgentInput{
			Subject: "dusty", Sponsors: nil, FallbackGroup: "", Creator: "prn-a",
		}},
		{name: "six sponsors", in: principal.AgentInput{
			Subject: "dusty", Sponsors: six, FallbackGroup: "", Creator: "prn-a",
		}},
		{name: "a repeated sponsor", in: principal.AgentInput{
			Subject: "dusty", Sponsors: []string{"prn-a", "prn-a"}, FallbackGroup: "", Creator: "prn-a",
		}},
		{name: "a sponsor that is not a principal ID", in: principal.AgentInput{
			Subject: "dusty", Sponsors: []string{"sponsor@example.com"}, FallbackGroup: "", Creator: "prn-a",
		}},
		{name: "a creator that is not a principal ID", in: principal.AgentInput{
			Subject: "dusty", Sponsors: []string{"prn-a"}, FallbackGroup: "", Creator: "admin",
		}},
		{name: "a fallback group that is not a group ID", in: principal.AgentInput{
			Subject: "dusty", Sponsors: []string{"prn-a"}, FallbackGroup: "prn-a", Creator: "prn-a",
		}},
		{name: "a subject other than dusty", in: principal.AgentInput{
			Subject: "other", Sponsors: []string{"prn-a"}, FallbackGroup: "", Creator: "prn-a",
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRefusalFixture(t)

			if _, err := f.svc.CreateAgent(t.Context(), testEntry(), tc.in); err == nil {
				t.Fatalf("CreateAgent of %s = nil, want an error", tc.name)
			}

			wantOneDeniedEntry(t, f.store, tc.name, "the agent record is not valid")
		})
	}
}

// TestCreateAgentAuditsEachStoreRefusal proves that CreateAgent writes one
// denied entry when the store refuses a well formed input: a sponsor that is
// not a person, and a second subject dusty.
func TestCreateAgentAuditsEachStoreRefusal(t *testing.T) {
	t.Parallel()

	t.Run("a sponsor that is a service principal", func(t *testing.T) {
		t.Parallel()

		f := newRefusalFixture(t)

		in := principal.AgentInput{
			Subject: "dusty", Sponsors: []string{f.service.ID}, FallbackGroup: "", Creator: f.person.ID,
		}

		if _, err := f.svc.CreateAgent(t.Context(), testEntry(), in); err == nil {
			t.Fatal("CreateAgent with a service sponsor = nil, want an error")
		}

		wantOneDeniedEntry(t, f.store, "a service sponsor", "the store refused the agent record")
	})

	t.Run("a second subject dusty", func(t *testing.T) {
		t.Parallel()

		f := newRefusalFixture(t)

		in := principal.AgentInput{
			Subject: "dusty", Sponsors: []string{f.person.ID}, FallbackGroup: "", Creator: f.person.ID,
		}

		if _, err := f.svc.CreateAgent(t.Context(), testEntry(), in); err != nil {
			t.Fatalf("first CreateAgent = %v, want nil", err)
		}

		if got := deniedEntries(t, f.store); len(got) != 0 {
			t.Fatalf("denied entries after the first CreateAgent = %d, want 0", len(got))
		}

		if _, err := f.svc.CreateAgent(t.Context(), testEntry(), in); err == nil {
			t.Fatal("second CreateAgent = nil, want an error")
		}

		wantOneDeniedEntry(t, f.store, "a second dusty", "the store refused the agent record")
	})
}
