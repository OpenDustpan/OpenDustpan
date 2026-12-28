package classificationstore_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/store/classificationstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

const personID = "prn-a"

// fakeTx is a transaction whose reads give the rows of the fields, and whose
// writes change the number of rows that a test wants. The embedded interface is
// nil, so a call that a test does not expect fails it.
type fakeTx struct {
	classificationstore.Tx

	person  classificationstore.PrincipalRow
	rules   []classificationstore.RuleRow
	page    []classificationstore.PrincipalRow
	agents  []string
	changed int64
}

func (f *fakeTx) Rules(context.Context) ([]classificationstore.RuleRow, error) { return f.rules, nil }

func (f *fakeTx) Rule(context.Context, string) (classificationstore.RuleRow, bool, error) {
	return f.rules[0], true, nil
}

func (f *fakeTx) UpdateRule(context.Context, classificationstore.RuleRow, int64) (int64, error) {
	return f.changed, nil
}

func (f *fakeTx) InsertRule(context.Context, classificationstore.RuleRow) (int64, error) {
	return 1, nil
}

func (f *fakeTx) ByID(context.Context, string) (classificationstore.PrincipalRow, bool, error) {
	return f.person, true, nil
}

func (f *fakeTx) BySubject(context.Context, string) (classificationstore.PrincipalRow, bool, error) {
	return f.person, true, nil
}

func (f *fakeTx) Page(context.Context, string, int) ([]classificationstore.PrincipalRow, error) {
	return f.page, nil
}

func (f *fakeTx) PutUsername(context.Context, string, string) (int64, error) { return f.changed, nil }

func (f *fakeTx) PutClassification(
	context.Context, string, string, serviceclass.Classification,
) (int64, error) {
	return 1, nil
}

func (f *fakeTx) MakeService(context.Context, string, int64) (int64, error)  { return f.changed, nil }
func (f *fakeTx) EndSessions(context.Context, string, int64) (int64, error)  { return 0, nil }
func (f *fakeTx) RevokeTokens(context.Context, string, int64) (int64, error) { return 0, nil }

func (f *fakeTx) Kept(context.Context, string, int64) (classificationstore.Kept, error) {
	return classificationstore.Kept{Groups: 0, Grants: 0, Triggers: 0, RunningJobs: 0, WaitingJobs: 0}, nil
}

func (f *fakeTx) AgentsWithNoSponsor(context.Context, string) ([]string, error) { return f.agents, nil }

func (f *fakeTx) KeepSiteAdministrator(_ context.Context, change func() error) error { return change() }

func at() time.Time { return time.UnixMilli(1_700_000_000_000).UTC() }

func ruleRow(id, glob string) classificationstore.RuleRow {
	return classificationstore.RuleRow{
		ID: id, Glob: glob, Existing: "skip", OwnerID: "", CreatedBy: "ana", CreatedAtMs: at().UnixMilli(),
		UpdatedAtMs: at().UnixMilli(), Revision: 1,
	}
}

func personRow(id, username string) classificationstore.PrincipalRow {
	return classificationstore.PrincipalRow{
		Record: principal.Principal{
			CreatedAt: at(), UpdatedAt: at(), DisabledAt: time.Time{}, ID: id, Subject: "corp:" + id, DisplayName: "",
			Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "", GroupCount: 0, BreakGlass: false,
		},
		Username: username, RuleID: "", ClassifiedBy: "", OwnerID: "", ClassifiedAtMs: 0, SignedIn: true,
		TempAdmin: false, HasAccount: username != "",
	}
}

func newFake(changed int64) *fakeTx {
	return &fakeTx{
		Tx: nil, person: personRow(personID, "alice"), page: nil, agents: nil, changed: changed,
		rules: []classificationstore.RuleRow{ruleRow("scr-a", "svc-*")},
	}
}

func entry() *audit.Entry {
	var e audit.Entry

	e.At = at()

	return &e
}

func signIn(username string) classificationstore.SignIn {
	return classificationstore.SignIn{
		Decide: serviceclass.DecideSignIn, Try: serviceclass.Attempt{At: at(), By: "sign-in", Username: username},
	}
}

func write(t *testing.T, owner string) serviceclass.RuleWrite {
	t.Helper()

	glob, err := serviceclass.NewGlob("bot-*")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}

	return serviceclass.RuleWrite{At: at(), Glob: glob, OwnerID: owner, Existing: serviceclass.ExistingSkip}
}

// TestStatementThatChangesNoRow proves that a statement that changed no row
// fails the write, as if the check before it had failed.
func TestStatementThatChangesNoRow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		want error
		run  func(tx *fakeTx) error
		name string
	}{
		{name: "an update of a rule", want: serviceclass.ErrRuleStale, run: func(tx *fakeTx) error {
			u := classificationstore.RuleUpdate{ID: "scr-a", Write: write(t, ""), Revision: 1}
			_, _, err := classificationstore.UpdateRule(t.Context(), tx, u, entry())

			return err
		}},
		{name: "the change of the kind", want: serviceclass.ErrNotClassifiable, run: func(tx *fakeTx) error {
			_, err := classificationstore.Apply(t.Context(), tx, "corp:prn-a", signIn("svc-a"), entry())

			return err
		}},
		{name: "a rename", want: serviceclass.ErrNotClassifiable, run: func(tx *fakeTx) error {
			_, err := classificationstore.Apply(t.Context(), tx, "corp:prn-a", signIn("bob"), entry())

			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if err := tc.run(newFake(1)); err != nil {
				t.Errorf("with one changed row: %v", err)
			}

			if err := tc.run(newFake(0)); !errors.Is(err, tc.want) {
				t.Errorf("with no changed row = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestUpdateOfAnotherRevision gives an update of an old revision to a statement
// that would change the row.
func TestUpdateOfAnotherRevision(t *testing.T) {
	t.Parallel()

	tx := newFake(1)
	tx.rules[0].Revision = 2

	u := classificationstore.RuleUpdate{ID: "scr-a", Write: write(t, ""), Revision: 1}

	_, _, err := classificationstore.UpdateRule(t.Context(), tx, u, entry())
	if !errors.Is(err, serviceclass.ErrRuleStale) {
		t.Errorf("update of an old revision = %v, want ErrRuleStale", err)
	}
}

// TestRowsThatNoRuleMayChange gives the shared steps the rows that the queries
// leave out.
func TestRowsThatNoRuleMayChange(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(row *classificationstore.PrincipalRow){
		"a break-glass account":     func(row *classificationstore.PrincipalRow) { row.Record.BreakGlass = true },
		"a temporary administrator": func(row *classificationstore.PrincipalRow) { row.TempAdmin = true },
	} {
		tx := newFake(1)
		change(&tx.person)

		_, err := classificationstore.Apply(t.Context(), tx, "corp:prn-a", signIn("svc-a"), entry())
		if !errors.Is(err, serviceclass.ErrNotClassifiable) {
			t.Errorf("%s = %v, want ErrNotClassifiable", name, err)
		}
	}

	tx := newFake(1)
	tx.person.Record.Namespace = "acme"

	r, err := serviceclass.CreateRule(write(t, personID), "ana")
	if err != nil {
		t.Fatalf("rule: %v", err)
	}

	_, err = classificationstore.CreateRule(t.Context(), tx, r, entry())
	if !errors.Is(err, serviceclass.ErrOwnerInvalid) {
		t.Errorf("owner of a namespace = %v, want ErrOwnerInvalid", err)
	}
}

// TestLongListsStayInTheLimitOfAnEntry proves that a list of IDs that is longer
// than a change is cut, and that the entry says so.
func TestLongListsStayInTheLimitOfAnEntry(t *testing.T) {
	t.Parallel()

	const ids = 9000

	tx := newFake(1)
	for i := range ids {
		tx.agents = append(tx.agents, fmt.Sprintf("prn-%0120d", i))
	}

	e := entry()

	out, err := classificationstore.Apply(t.Context(), tx, "corp:prn-a", signIn("svc-a"), e)
	if err != nil || len(out.Ended.Agents) != ids {
		t.Fatalf("classify = %d agents, %v; want %d", len(out.Ended.Agents), err, ids)
	}

	values := map[string]string{}
	for _, c := range e.Changes {
		values[c.Key] = c.New
	}

	list := values["agentsWithNoSponsor"]
	if len(list) > audit.MaxChangeValueLen || !strings.HasPrefix(list, tx.agents[0]+"\n") {
		t.Errorf("the list has %d bytes, want at most %d", len(list), audit.MaxChangeValueLen)
	}

	if values["agentsWithNoSponsorComplete"] != "false" {
		t.Error("the entry does not say that the list is cut")
	}
}
