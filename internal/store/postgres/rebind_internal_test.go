package postgres

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/dirrebind/dirrebindtest"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestDirectoryRebindConformance runs the suite of the rebind of an LDAP
// provider and of a lost record.
func TestDirectoryRebindConformance(t *testing.T) {
	t.Parallel()

	dirrebindtest.Run(t, func(t *testing.T) dirrebindtest.Harness {
		t.Helper()

		st := openChangeOrderStore(t)

		return dirrebindtest.Harness{
			Store: st, Rebinder: st, Configs: st, Outbox: st.Notifications(), Audit: st, State: st,
			Groups: func(m principal.GroupMapper) principal.GroupClaimApplier {
				return st.GroupClaimApplier(m, dirrebindtest.NoProtectedGroups, dirrebindtest.CoverAll)
			},
			Exec: func(t *testing.T, statement string) {
				t.Helper()

				if err := st.ExecForTest(t.Context(), statement); err != nil {
					t.Fatalf("seed: %v", err)
				}
			},
		}
	})
}

// TestInsertBindingKeepsARecord proves that a start that lost the race for the
// record of an ID returns no error, also when a person signed in since then.
func TestInsertBindingKeepsARecord(t *testing.T) {
	t.Parallel()

	st := openChangeOrderStore(t)
	at := time.Unix(1, 0)

	if err := insertBinding(t.Context(), st.queries, "corp", "ldap:ldaps://a.example#entryUUID", at); err != nil {
		t.Fatalf("first binding: %v", err)
	}

	err := st.CreatePrincipal(t.Context(), principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-zoe", Subject: "corp:zoe", DisplayName: "",
		Kind: principal.KindPerson, Source: principal.SourceLDAP, Namespace: "", GroupCount: 0, BreakGlass: false,
	}, storetest.ServerChange(at, principal.Ref("prn-zoe")))
	if err != nil {
		t.Fatalf("create the person: %v", err)
	}

	err = insertBinding(t.Context(), st.queries, "corp", "ldap:ldaps://b.example#entryUUID", at)
	if err != nil {
		t.Fatalf("second binding: %v", err)
	}

	got, err := st.queries.GetOIDCProviderIssuer(t.Context(), "corp")
	if err != nil || got != "ldap:ldaps://a.example#entryUUID" {
		t.Fatalf("record = %q, %v, want the first one", got, err)
	}
}
