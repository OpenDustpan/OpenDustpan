package previewexemption_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	pe "opendustpan.org/opendustpan/internal/previewexemption"
)

func start() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }

func record() pe.Record {
	return pe.Record{
		Scope: pe.Scope{
			NamespaceID: "ns-one",
			UnitID:      "unit-one",
			RuleID:      "rule-one",
			Revision:    "rev-one",
			ClassID:     "class-one",
		},
		PrincipalID: "prn-Actor",
		CreatorID:   "prn-Creator",
		Reason:      "Canary maintenance",
		Created:     start(),
		Expiry:      pe.Dated,
		End:         start().Add(2 * time.Hour),
	}
}

func facts() pe.Facts {
	return pe.Facts{
		TrustedExtra: true,
		Scope:        record().Scope,
		Base:         "base-one", Head: "head-one",
		Evidence: pe.Evidence{
			Scope:    record().Scope,
			Verified: true,
			Base:     "base-one", Head: "head-one",
			Complete: true,
			Pushers: []pe.Pusher{
				{PrincipalID: "prn-Actor", Linked: true, Member: true},
				{PrincipalID: "prn-Actor", Linked: true, Member: true},
			},
		},
		Gates: pe.Gates{
			Fork:            pe.Pass,
			AuthorGrant:     pe.Pass,
			PlanPolicy:      pe.Pass,
			PlatformLimits:  pe.Pass,
			ProfileAccess:   pe.Pass,
			CredentialFlags: pe.Pass,
			IdentityFlag:    pe.Pass,
		},
	}
}

func newRule(t *testing.T, r pe.Record) pe.Exemption {
	t.Helper()
	e, err := pe.New(r)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestPreviewExemption(t *testing.T) {
	t.Parallel()
	r := record()
	got := newRule(t, r).Check(facts(), start())
	if got != (pe.Decision{Outcome: pe.WaiveExtra, Code: "matched", Record: r}) {
		t.Fatal("wrong waiver record")
	}
}

func checkRefusal(t *testing.T, f pe.Facts, out pe.Outcome, code string) {
	t.Helper()
	var empty pe.Record
	got := newRule(t, record()).Check(f, start())
	if got != (pe.Decision{Outcome: out, Code: code, Record: empty}) {
		t.Errorf("want %s without record, got %s", code, got.Code)
	}
}

func TestPreviewExemptionPolicy(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*pe.Facts){
		"branch":    func(f *pe.Facts) { f.TrustedExtra = false },
		"namespace": func(f *pe.Facts) { f.Scope.NamespaceID = "ns-canary" },
		"unit":      func(f *pe.Facts) { f.Scope.UnitID = "unit-canary" },
		"rule":      func(f *pe.Facts) { f.Scope.RuleID = "rule-canary" },
		"revision":  func(f *pe.Facts) { f.Scope.Revision = "rev-canary" },
		"class":     func(f *pe.Facts) { f.Scope.ClassID = "class-canary" },
	} {
		t.Run(
			name,
			func(t *testing.T) {
				t.Parallel()
				f := facts()
				change(&f)
				f.Evidence.Scope = f.Scope
				checkRefusal(t, f, pe.Deny, "policy")
			},
		)
	}
}

func TestPreviewExemptionActor(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*pe.Facts){
		"no base":            func(f *pe.Facts) { f.Base = ""; f.Evidence.Base = "" },
		"base moved":         func(f *pe.Facts) { f.Base = "base-new" },
		"no head":            func(f *pe.Facts) { f.Head = ""; f.Evidence.Head = "" },
		"stale":              func(f *pe.Facts) { f.Evidence.Head = "previous" },
		"partial":            func(f *pe.Facts) { f.Evidence.Complete = false },
		"forged":             func(f *pe.Facts) { f.Evidence.Verified = false },
		"foreign proof":      func(f *pe.Facts) { f.Evidence.Scope.NamespaceID = "ns-canary" },
		"author only":        func(f *pe.Facts) { f.Evidence.Pushers = nil },
		"unlinked":           func(f *pe.Facts) { f.Evidence.Pushers[1].Linked = false },
		"membership revoked": func(f *pe.Facts) { f.Evidence.Pushers[1].Member = false },
		"mixed":              func(f *pe.Facts) { f.Evidence.Pushers[1].PrincipalID = "prn-actor" },
		"unknown":            func(f *pe.Facts) { f.Evidence.Pushers[0].PrincipalID = "" },
	} {
		t.Run(name, func(t *testing.T) { t.Parallel(); f := facts(); change(&f); checkRefusal(t, f, pe.Wait, "actor") })
	}
}

func TestPreviewExemptionUnflagged(t *testing.T) {
	t.Parallel()
	f := facts()
	f.Gates.CredentialFlags = pe.Pending
	checkRefusal(t, f, pe.Wait, "credential_flags")
	f.Gates.IdentityFlag = pe.Block
	checkRefusal(t, f, pe.Deny, "identity_flag")
}

func TestIndependent(t *testing.T) {
	t.Parallel()
	for code, field := range map[string]func(*pe.Gates) *pe.Result{
		"fork":             func(g *pe.Gates) *pe.Result { return &g.Fork },
		"author_grant":     func(g *pe.Gates) *pe.Result { return &g.AuthorGrant },
		"plan_policy":      func(g *pe.Gates) *pe.Result { return &g.PlanPolicy },
		"platform_limits":  func(g *pe.Gates) *pe.Result { return &g.PlatformLimits },
		"profile_access":   func(g *pe.Gates) *pe.Result { return &g.ProfileAccess },
		"credential_flags": func(g *pe.Gates) *pe.Result { return &g.CredentialFlags },
		"identity_flag":    func(g *pe.Gates) *pe.Result { return &g.IdentityFlag },
	} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			f := facts()
			for _, v := range []pe.Result{0, pe.Block, 255} {
				*field(&f.Gates) = v
				checkRefusal(t, f, pe.Deny, code)
			}
			*field(&f.Gates) = pe.Pending
			checkRefusal(t, f, pe.Wait, code)
		})
	}
}

func TestLifetime(t *testing.T) {
	var empty pe.Record
	var none pe.Event
	t.Parallel()
	r := record()
	e := newRule(t, r)
	for _, tc := range []struct {
		at   time.Time
		kind pe.Kind
		code string
	}{
		{start().Add(-1), "", "inactive"},
		{start(), "", "matched"},
		{r.End.Add(-time.Hour - 1), "", "matched"},
		{r.End.Add(-time.Hour), pe.Notice, "matched"},
		{r.End.Add(-1), pe.Notice, "matched"},
		{r.End, pe.Lapse, "expired"},
		{r.End.Add(1), pe.Lapse, "expired"},
	} {
		want := none
		if tc.kind != "" {
			want = pe.Event{Kind: tc.kind, Record: r}
		}
		if e.Due(tc.at, time.Hour) != want {
			t.Error("wrong event at", tc.at)
		}
		got := e.Check(facts(), tc.at)
		if tc.code == "matched" {
			if got != (pe.Decision{Outcome: pe.WaiveExtra, Code: tc.code, Record: r}) {
				t.Error("missing waiver")
			}
		} else if got != (pe.Decision{Outcome: pe.Wait, Code: tc.code, Record: empty}) {
			t.Error("wrong refusal")
		}
	}
	r.Expiry = pe.NoExpiry
	r.End = time.Time{}
	permanent := newRule(t, r)
	later := start().AddDate(10, 0, 0)
	if permanent.Due(later, time.Hour) != none ||
		permanent.Check(facts(), later) != (pe.Decision{Outcome: pe.WaiveExtra, Code: "matched", Record: r}) {
		t.Error("wrong no-expiry record")
	}
}

func TestRecord(t *testing.T) {
	var empty pe.Record
	var none pe.Event
	t.Parallel()
	for name, change := range map[string]func(*pe.Record){
		"namespace":       func(r *pe.Record) { r.Scope.NamespaceID = "" },
		"unit":            func(r *pe.Record) { r.Scope.UnitID = "" },
		"rule":            func(r *pe.Record) { r.Scope.RuleID = "" },
		"revision":        func(r *pe.Record) { r.Scope.Revision = "" },
		"class":           func(r *pe.Record) { r.Scope.ClassID = "" },
		"creator":         func(r *pe.Record) { r.CreatorID = "canary" },
		"principal":       func(r *pe.Record) { r.PrincipalID = "prn-" },
		"wrong namespace": func(r *pe.Record) { r.Scope.NamespaceID = "canary" },
		"bad unit":        func(r *pe.Record) { r.Scope.UnitID = "unit.canary" },
		"long":            func(r *pe.Record) { r.Reason = strings.Repeat("X", 513) },
		"utf8":            func(r *pe.Record) { r.Reason = "canary\xff" },
		"hidden":          func(r *pe.Record) { r.Reason = "canary\u202e" },
		"missing reason":  func(r *pe.Record) { r.Reason = " " },
		"control":         func(r *pe.Record) { r.Reason = "canary\ntext" },
		"created":         func(r *pe.Record) { r.Created = time.Time{} },
		"missing choice":  func(r *pe.Record) { r.Expiry = "" },
		"unknown":         func(r *pe.Record) { r.Expiry = "other" },
		"contradiction":   func(r *pe.Record) { r.Expiry = pe.NoExpiry },
		"empty end":       func(r *pe.Record) { r.End = time.Time{} },
		"past":            func(r *pe.Record) { r.End = r.Created },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := record()
			change(&r)
			e, err := pe.New(r)
			if !errors.Is(err, pe.ErrInvalid) || err.Error() != "invalid preview exemption" || e != (pe.Exemption{}) {
				t.Fatal("invalid record accepted")
			}
			if e.Check(facts(), start()) != (pe.Decision{Outcome: pe.Deny, Code: "policy", Record: empty}) ||
				e.Due(start(), time.Hour) != none {
				t.Error("invalid record used")
			}
		})
	}
}

func TestNoticeInterval(t *testing.T) {
	t.Parallel()
	var none pe.Event
	r := record()
	rule := newRule(t, r)
	if rule.Due(start().Add(-1), 3*time.Hour) != none ||
		rule.Due(start(), 3*time.Hour) != (pe.Event{Kind: pe.Notice, Record: r}) ||
		rule.Due(r.End.Add(-1), 0) != none ||
		rule.Due(r.End, -1) != (pe.Event{Kind: pe.Lapse, Record: r}) {
		t.Error("wrong notice interval")
	}
}

func TestRestoredScope(t *testing.T) {
	t.Parallel()
	var empty pe.Record
	var zero pe.Exemption
	var scope pe.Scope
	want := pe.Decision{Outcome: pe.Deny, Code: "policy", Record: empty}
	f := facts()
	f.Scope = scope
	f.Evidence.Scope = scope
	if zero.Check(f, start()) != want {
		t.Error("zero rule accepted")
	}
	r := record()
	r.Scope.NamespaceID = "ns-canary"
	r.CreatorID = "prn-Canary"
	r.Reason = "canary metadata"
	if newRule(t, r).Check(facts(), start()) != want {
		t.Error("foreign record disclosed")
	}
}
