package classificationstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/classificationstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

const ruleID = "scr-1"

func goodRule() classificationstore.RuleRow {
	return classificationstore.RuleRow{
		ID: ruleID, Namespace: "acme", Kind: "glob", Matcher: `{"text":"svc-*"}`, Existing: "apply", OwnerID: "",
		CreatedBy: "admin", CreatedAtMs: 1000, UpdatedAtMs: 1000, Revision: 1,
	}
}

func goodExternal() classificationstore.ExternalRow {
	return classificationstore.ExternalRow{
		Principal: principal.Principal{
			CreatedAt: time.UnixMilli(1000), UpdatedAt: time.UnixMilli(1000), DisabledAt: time.Time{}, ID: "prn-1",
			Subject: "gitlab:42", DisplayName: "", Kind: principal.KindService, Source: principal.SourceOIDC,
			Namespace: "", GroupCount: 0, BreakGlass: false,
		},
		ExternalSource: "gitlab:gitlab.example.com", ExternalID: "42", Username: "svc-a", RuleID: ruleID,
		ClassifiedBy: "admin", OwnerID: "", ClassifiedAtMs: 1000,
	}
}

// TestRuleHostileRows sends rows that the server never stores straight to the
// reader of a row.
func TestRuleHostileRows(t *testing.T) {
	t.Parallel()

	if _, err := classificationstore.Rule(goodRule()); err != nil {
		t.Fatalf("a good row = %v, want nil", err)
	}

	for name, change := range map[string]func(r *classificationstore.RuleRow){
		"a glob that matches all":    func(r *classificationstore.RuleRow) { r.Matcher = `{"text":"*"}` },
		"an unknown kind":            func(r *classificationstore.RuleRow) { r.Kind = "regex" },
		"no kind":                    func(r *classificationstore.RuleRow) { r.Kind = "" },
		"no JSON":                    func(r *classificationstore.RuleRow) { r.Matcher = "" },
		"an unknown field":           func(r *classificationstore.RuleRow) { r.Matcher = `{"text":"svc-*","x":1}` },
		"text after the matcher":     func(r *classificationstore.RuleRow) { r.Matcher = `{"text":"svc-*"}{}` },
		"values of a glob":           func(r *classificationstore.RuleRow) { r.Matcher = `{"text":"svc-*","values":["a"]}` },
		"a claim with no values":     func(r *classificationstore.RuleRow) { r.Kind, r.Matcher = "claim", `{"text":"a"}` },
		"a claim on iss":             func(r *classificationstore.RuleRow) { r.Kind, r.Matcher = "claim", `{"text":"iss","values":["a"]}` },
		"a group by its name":        func(r *classificationstore.RuleRow) { r.Kind, r.Matcher = "ldap-group", `{"text":"cn=a"}` },
		"a bad namespace":            func(r *classificationstore.RuleRow) { r.Namespace = "a/b" },
		"a bad ID":                   func(r *classificationstore.RuleRow) { r.ID = "x" },
		"an unknown existing choice": func(r *classificationstore.RuleRow) { r.Existing = "force" },
		"a bad owner":                func(r *classificationstore.RuleRow) { r.OwnerID = "alice" },
		"no creator":                 func(r *classificationstore.RuleRow) { r.CreatedBy = "" },
		"revision 0":                 func(r *classificationstore.RuleRow) { r.Revision = 0 },
	} {
		row := goodRule()
		change(&row)

		if _, err := classificationstore.Rule(row); !errors.Is(err, classificationstore.ErrCorrupt) {
			t.Errorf("%s = %v, want ErrCorrupt", name, err)
		}
	}
}

// TestExternalHostileRows sends rows of principals that the server never
// stores straight to the reader of a row.
func TestExternalHostileRows(t *testing.T) {
	t.Parallel()

	if _, err := classificationstore.External(goodExternal()); err != nil {
		t.Fatalf("a good row = %v, want nil", err)
	}

	for name, change := range map[string]func(r *classificationstore.ExternalRow){
		"no source":                  func(r *classificationstore.ExternalRow) { r.ExternalSource = "" },
		"no external ID":             func(r *classificationstore.ExternalRow) { r.ExternalID = "" },
		"no username":                func(r *classificationstore.ExternalRow) { r.Username = "" },
		"a rule with no time":        func(r *classificationstore.ExternalRow) { r.ClassifiedAtMs = 0 },
		"a rule with no actor":       func(r *classificationstore.ExternalRow) { r.ClassifiedBy = "" },
		"a time with no rule":        func(r *classificationstore.ExternalRow) { r.RuleID = "" },
		"a classified person":        func(r *classificationstore.ExternalRow) { r.Principal.Kind = principal.KindPerson },
		"a classified agent":         func(r *classificationstore.ExternalRow) { r.Principal.Kind = principal.KindAgent },
		"a classified break-glass":   func(r *classificationstore.ExternalRow) { r.Principal.BreakGlass = true },
		"an owner that is no person": func(r *classificationstore.ExternalRow) { r.OwnerID = "x" },
	} {
		row := goodExternal()
		change(&row)

		if _, err := classificationstore.External(row); !errors.Is(err, classificationstore.ErrCorrupt) {
			t.Errorf("%s = %v, want ErrCorrupt", name, err)
		}
	}
}

// TestCheckScope refuses a fence of another scope.
func TestCheckScope(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fence namespace.Fence
		ns    namespace.Name
		ok    bool
	}{
		{namespace.Fence{Namespace: "", FailoverVersion: 0}, "", true},
		{namespace.Fence{Namespace: "acme", FailoverVersion: 1}, "acme", true},
		{namespace.Fence{Namespace: "beta", FailoverVersion: 1}, "acme", false},
		{namespace.Fence{Namespace: "", FailoverVersion: 0}, "acme", false},
		{namespace.Fence{Namespace: "acme", FailoverVersion: 1}, "", false},
		{namespace.Fence{Namespace: "", FailoverVersion: 1}, "", false},
	} {
		err := classificationstore.CheckScope(principal.ClassificationWrite{Fence: tc.fence, Entry: entry()}, tc.ns)
		if (err == nil) != tc.ok || (!tc.ok && !errors.Is(err, principal.ErrInvalid)) {
			t.Errorf("fence %+v in %q = %v, want allowed = %t", tc.fence, tc.ns, err, tc.ok)
		}
	}
}

func entry() audit.Entry {
	var e audit.Entry

	e.At, e.Subject = time.UnixMilli(5000), "admin"

	return e
}

// fakeTx answers the reads of one rule write. A call of another method
// panics, because the embedded interface is nil.
type fakeTx struct {
	classificationstore.Tx

	row        classificationstore.ExternalRow
	records    int64
	classified int64
	calls      int
}

func (f *fakeTx) InsertRule(context.Context, classificationstore.RuleRow) (int64, error) {
	return 1, nil
}

func (f *fakeTx) CountRules(context.Context, string) (int64, error) { return 1, nil }

func (f *fakeTx) PersonRecords(context.Context, string) (int64, error) { return f.records, nil }

func (f *fakeTx) Unclassified(context.Context, string) ([]classificationstore.ExternalRow, error) {
	return []classificationstore.ExternalRow{f.row}, nil
}

func (f *fakeTx) Classify(context.Context, string, principal.Classification) (int64, error) {
	f.calls++

	return f.classified, nil
}

// TestCreateRuleClassifyGuards checks the guards of one classification, with
// a transaction that would accept each write.
func TestCreateRuleClassifyGuards(t *testing.T) {
	t.Parallel()

	person := goodExternal()
	person.Principal.Kind, person.RuleID, person.ClassifiedBy, person.ClassifiedAtMs = principal.KindPerson, "", "", 0

	breakGlass := person
	breakGlass.Principal.BreakGlass = true

	for _, tc := range []struct {
		want  error
		name  string
		tx    fakeTx
		calls int
	}{
		{nil, "a person", fakeTx{Tx: nil, row: person, records: 0, classified: 1, calls: 0}, 1},
		{
			principal.ErrBreakGlassKind, "a break-glass account",
			fakeTx{Tx: nil, row: breakGlass, records: 0, classified: 1, calls: 0},
			0,
		},
		{
			principal.ErrPersonRecords, "a person with a password",
			fakeTx{Tx: nil, row: person, records: 1, classified: 1, calls: 0},
			0,
		},
		{
			principal.ErrNotFound, "a statement that changes no row",
			fakeTx{Tx: nil, row: person, records: 0, classified: 0, calls: 0},
			1,
		},
	} {
		row := goodRule()
		row.Namespace = ""

		r, err := classificationstore.Rule(row)
		if err != nil {
			t.Fatalf("rule: %v", err)
		}

		e := entry()

		w, err := classificationstore.CheckRule(r, "", principal.ClassificationWrite{
			Fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, Entry: e,
		})
		if err != nil {
			t.Fatalf("check the rule: %v", err)
		}

		_, err = classificationstore.CreateRule(t.Context(), &tc.tx, w, &e)
		if !errors.Is(err, tc.want) || tc.tx.calls != tc.calls {
			t.Errorf("%s = %v with %d statements, want %v with %d", tc.name, err, tc.tx.calls, tc.want, tc.calls)
		}
	}
}
