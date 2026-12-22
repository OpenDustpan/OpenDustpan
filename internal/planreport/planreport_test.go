package planreport_test

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/planreport"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/reviewrequest"
)

const (
	commit    = "0123456789abcdef0123456789abcdef01234567"
	approvers = "a person with the role operator"
)

func unit(id string, state planreport.State) planreport.Unit {
	u := planreport.Unit{
		ID: id, Name: "acme/" + id, State: state, Changes: nil, OutputsOnly: false, Approvers: "", ApprovalDue: false,
		URL: "https://dustpan.example.com/changes/" + id,
	}
	if state == planreport.StateNeedsApproval {
		u.Approvers = approvers
	}

	if state == planreport.StateChanged {
		u.Changes = []planreport.Change{{Address: "aws_vpc.main", Kind: reviewrequest.OperationCreate}}
	}

	return u
}

func report(t *testing.T, units ...planreport.Unit) *planreport.Report {
	t.Helper()

	r, err := planreport.New(commit, units)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return r
}

func TestSummary(t *testing.T) {
	t.Parallel()

	const (
		running, changed, unchanged = planreport.StateRunning, planreport.StateChanged, planreport.StateUnchanged
		failed, missing             = planreport.StateFailed, planreport.StateMissing
		needs                       = planreport.StateNeedsApproval
	)

	for _, tt := range []struct {
		name   string
		states []planreport.State
		want   forge.StatusState
		text   string
	}{
		{"one needs an approval", []planreport.State{changed, needs}, forge.StatusPending, "1 of 2 wait for a preview approval by " + approvers},
		{"an approval, a run and a failure", []planreport.State{failed, running, needs}, forge.StatusPending, "preview approval by " + approvers},
		{"changes and no change", []planreport.State{changed, unchanged}, forge.StatusSuccess, "Plans that succeeded: 2."},
		{"one runs", []planreport.State{changed, running}, forge.StatusPending, "1 of 2 plans still run."},
		{"one runs and one failed", []planreport.State{failed, running}, forge.StatusPending, "1 of 2 plans still run."},
		{"one failed", []planreport.State{changed, failed}, forge.StatusFailure, "acme/u1"},
		{"one missing", []planreport.State{missing, changed}, forge.StatusFailure, "acme/u0"},
		{"three bad", []planreport.State{failed, missing, failed}, forge.StatusFailure, "acme/u0 and 2 more"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			units := make([]planreport.Unit, 0, len(tt.states))
			for i, s := range tt.states {
				units = append(units, unit(fmt.Sprintf("u%d", i), s))
			}

			got := report(t, units...).Summary()
			if got.State != tt.want || !strings.Contains(got.Description, tt.text) ||
				got.Context != "opendustpan/plans" {
				t.Fatalf("Summary = %+v, want %s with %q", got, tt.want, tt.text)
			}

			if err := forge.ValidateStatus(got); err != nil {
				t.Fatalf("ValidateStatus: %v", err)
			}
		})
	}
}

// TestApprovalDuePasses proves that a unit that waits for an approval does not
// fail the check, and that the comment says that it waits.
func TestApprovalDuePasses(t *testing.T) {
	t.Parallel()

	u := unit("u1", planreport.StateChanged)
	u.ApprovalDue = true
	r := report(t, u)

	if s := r.Summary(); s.State != forge.StatusSuccess || !strings.Contains(s.Description, "not an approval") {
		t.Errorf("Summary = %+v, want a success that is not an approval", s)
	}

	if c := r.Comment(); !strings.Contains(c, "| Changes. Waits for an approval |") {
		t.Errorf("the comment does not name the approval:\n%s", c)
	}
}

func TestUnitChecks(t *testing.T) {
	t.Parallel()

	long := unit("u2", planreport.StateFailed)
	long.Name = "a" + strings.Repeat("\u00e9", 255)
	long.URL = "http://dustpan.internal/changes/u2"

	checks := report(t, long, unit("u1", planreport.StateRunning), unit("u3", planreport.StateUnchanged)).UnitChecks()
	want := []forge.StatusState{forge.StatusPending, forge.StatusFailure, forge.StatusSuccess}

	if len(checks) != len(want) {
		t.Fatalf("got %d checks, want %d", len(checks), len(want))
	}

	for i, c := range checks {
		if c.State != want[i] || c.Context != fmt.Sprintf("opendustpan/plans/u%d", i+1) {
			t.Errorf("check %d = %+v, want the state %s", i, c, want[i])
		}

		if err := forge.ValidateStatus(c); err != nil {
			t.Errorf("check %d: %v", i, err)
		}
	}

	if checks[1].TargetURL != "" || checks[0].TargetURL == "" {
		t.Errorf("addresses = %q and %q, want one for https only", checks[0].TargetURL, checks[1].TargetURL)
	}
}

// TestNoUnits passes with the sentence that no unit is affected, and New refuses
// an empty list, so that a match that failed never gives a check that passes.
func TestNoUnits(t *testing.T) {
	t.Parallel()

	const text = "No stacks or workspaces affected"

	r, err := planreport.NoUnits(commit)
	if err != nil {
		t.Fatalf("NoUnits: %v", err)
	}

	if s := r.Summary(); s.State != forge.StatusSuccess || s.Description != text {
		t.Errorf("Summary = %+v, want a success with %q", s, text)
	}

	if got := r.Comment(); !strings.Contains(got, text) || strings.Contains(got, "|") {
		t.Errorf("the comment of no unit is\n%s", got)
	}

	if _, err = planreport.NoUnits("main"); !errors.Is(err, planreport.ErrInvalid) {
		t.Errorf("NoUnits of a branch name = %v, want ErrInvalid", err)
	}

	if err = newErr(commit); !errors.Is(err, planreport.ErrInvalid) {
		t.Errorf("New with no unit = %v, want ErrInvalid", err)
	}
}

func TestCommentRow(t *testing.T) {
	t.Parallel()

	u := unit("u1", planreport.StateChanged)
	u.Changes = []planreport.Change{
		{Address: "a", Kind: reviewrequest.OperationCreate},
		{Address: "b", Kind: reviewrequest.OperationUpdate},
		{Address: "c", Kind: reviewrequest.OperationReplaceCreateFirst},
		{Address: "d", Kind: reviewrequest.OperationReplaceDeleteFirst},
		{Address: "e", Kind: reviewrequest.OperationDelete},
	}

	got := report(t, u, unit("u0", planreport.StateUnchanged), unit("u2", planreport.StateFailed)).Comment()

	const row = "| <code>acme/u1</code> | Changes | 1 | 1 | 2 | 1 | <details><summary>Show</summary>" +
		"<br>create <code>a</code><br>update <code>b</code><br>replace <code>c</code><br>replace <code>d</code>" +
		"<br>delete <code>e</code></details> | " +
		`<a href="https&#58;//dustpan&#46;example&#46;com/changes/u1">Open</a> |`
	if !strings.Contains(got, row) {
		t.Errorf("the comment has no row\n%s\ngot\n%s", row, got)
	}

	if !strings.Contains(got, "| The plan failed | - | - | - | - | - |") ||
		!strings.Contains(got, "| No changes | 0 | 0 | 0 | 0 | - |") {
		t.Errorf("the counts of a failed plan or of a plan with no change are wrong:\n%s", got)
	}

	if bad, good := strings.Index(got, "acme/u2"), strings.Index(got, "acme/u0"); bad > good {
		t.Error("the failed unit is not first")
	}
}

// TestCommentEncodesHostileText puts text in a name and in an address that would
// add a cell, a link, a mention, markup or a hidden character.
func TestCommentEncodesHostileText(t *testing.T) {
	t.Parallel()

	for _, bad := range []string{
		"a|b", "a`b`", "</code><img src=x onerror=alert(1)>", "@acme/admins", "#12", "[x](https://evil.example)",
		"https://evil.example", "www.evil.example", "<!-- opendustpan:plan -->", "**b**", "__b__", "~~b~~", `a\|b`,
		"&lt;script&gt;", "a\n| b | c |", "a\r\nb", "a\u202eb", "a\u2028b", "a\x00b", "a\xffb", "$x$", "&#64;x", "ada@example.com", "![x](y)", "a;b", "\"onclick=\"",
	} {
		u := unit("u1", planreport.StateChanged)
		u.Changes[0].Address = bad
		got := report(t, u).Comment()

		_, row, _ := strings.Cut(got, "<br>create <code>")
		cell, _, _ := strings.Cut(row, "</code></details>")
		cell = strings.ReplaceAll(cell, "<span>&#64;</span>", "")

		if cell == "" || strings.ContainsAny(plainText(cell), "&#;!()|`<>@[]*_~\\\"'$:.\n\r\u202e\u2028\x00") ||
			!utf8.ValidString(cell) {
			t.Errorf("the address %q gives the cell %q", bad, cell)
		}

		if n := strings.Count(got, "\n"); n != 7 {
			t.Errorf("the address %q gives a comment of %d lines, want 7", bad, n)
		}
	}
}

// TestCommentKeepsANameInCode puts a mention in the name of a failed unit. A Git
// host makes no mention inside code.
func TestCommentKeepsANameInCode(t *testing.T) {
	t.Parallel()

	u := unit("u1", planreport.StateFailed)
	u.Name = "@acme/admins"

	const inCode = "<code><span>&#64;</span>acme/admins</code>"

	got := report(t, u).Comment()
	if n := strings.Count(got, "acme/admins"); n != 1 || !strings.Contains(got, inCode) {
		t.Errorf("the name is %d times in the comment, want one time in code:\n%s", n, got)
	}
}

// plainText returns the text of cell with no character reference.
func plainText(cell string) string { return regexp.MustCompile(`&#\d+;`).ReplaceAllString(cell, "") }

// TestCommentFits gives long lists and many rows, and checks the limit, the
// notices and that no tag is cut.
func TestCommentFits(t *testing.T) {
	t.Parallel()

	long := func(id string, n int) planreport.Unit {
		u := unit(id, planreport.StateChanged)
		u.Changes = nil

		for i := range n {
			u.Changes = append(u.Changes, planreport.Change{
				Address: fmt.Sprintf("module.a.aws_vpc.b[%d]", i), Kind: reviewrequest.OperationDelete,
			})
		}

		return u
	}

	many := manyUnits(planreport.MaxUnits)
	many[len(many)-1] = unit("u9999", planreport.StateFailed)

	for name, tt := range map[string]struct {
		units []planreport.Unit
		want  []string
	}{
		"one long list":  {[]planreport.Unit{long("u1", 5000)}, []string{"more. Open the details.", "| 5000 |"}},
		"two long lists": {[]planreport.Unit{long("u1", 5000), long("u2", 5000)}, []string{"acme/u1", "acme/u2"}},
		"many units":     {many, []string{"more stacks and workspaces are not in this table", "acme/u9999"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkFits(t, report(t, tt.units...).Comment(), tt.want)
		})
	}

	if n := strings.Count(report(t, long("u1", 5000), long("u2", 5000)).Comment(), "Open the details."); n != 2 {
		t.Errorf("%d of 2 long lists have a notice", n)
	}
}

// checkFits checks the size of a comment, its texts and that each tag is closed.
func checkFits(t *testing.T, got string, want []string) {
	t.Helper()

	if len(got) > planreport.MaxCommentBytes {
		t.Errorf("the comment has %d bytes", len(got))
	}

	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("the comment does not have %q", w)
		}
	}

	for _, tag := range []string{"details", "code", "summary"} {
		if o, c := strings.Count(got, "<"+tag+">"), strings.Count(got, "</"+tag+">"); o != c {
			t.Errorf("the comment opens %d %s and closes %d", o, tag, c)
		}
	}
}

func TestNewRefuses(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*planreport.Unit){
		"no ID":                             func(u *planreport.Unit) { u.ID = "" },
		"hostile ID":                        func(u *planreport.Unit) { u.ID = "a\nb" },
		"no name":                           func(u *planreport.Unit) { u.Name = "" },
		"long name":                         func(u *planreport.Unit) { u.Name = strings.Repeat("a", 513) },
		"hidden character":                  func(u *planreport.Unit) { u.Name = "a\u202eb" },
		"no state":                          func(u *planreport.Unit) { u.State = "" },
		"unknown state":                     func(u *planreport.Unit) { u.State = "good" },
		"failed and a list":                 func(u *planreport.Unit) { u.State = planreport.StateFailed },
		"unknown kind":                      func(u *planreport.Unit) { u.Changes[0].Kind = "read" },
		"no address":                        func(u *planreport.Unit) { u.Changes[0].Address = "" },
		"long address":                      func(u *planreport.Unit) { u.Changes[0].Address = strings.Repeat("a", 4097) },
		"approvers of a plan that ran":      func(u *planreport.Unit) { u.Approvers = approvers },
		"no approvers":                      func(u *planreport.Unit) { u.State, u.Changes = planreport.StateNeedsApproval, nil },
		"long approvers":                    func(u *planreport.Unit) { needApproval(u, strings.Repeat("a", 81)) },
		"hidden character in the approvers": func(u *planreport.Unit) { needApproval(u, "a\u202eb") },
		"approvers that are not UTF-8":      func(u *planreport.Unit) { needApproval(u, "a\xffb") },
		"name that is not UTF-8":            func(u *planreport.Unit) { u.Name = "a\xffb" },
		"failed and an approval":            func(u *planreport.Unit) { u.State, u.Changes, u.ApprovalDue = planreport.StateFailed, nil, true },
		"script URL with a host":            func(u *planreport.Unit) { u.URL = "javascript://example.com/%0aalert(1)" },
		"URL with no host":                  func(u *planreport.Unit) { u.URL = "https:///x" },
		"http URL with no host":             func(u *planreport.Unit) { u.URL = "http:///x" },
		"URL with a fragment":               func(u *planreport.Unit) { u.URL = "https://example.com/#/c/1" },
		"URL with a space":                  func(u *planreport.Unit) { u.URL = "https://example.com/a b" },
		"URL with a hidden character":       func(u *planreport.Unit) { u.URL = "http://example.com/\u202ea" },
		"unchanged and a list":              func(u *planreport.Unit) { u.State = planreport.StateUnchanged },
		"running and a list":                func(u *planreport.Unit) { u.State = planreport.StateRunning },
		"unchanged and an approval":         func(u *planreport.Unit) { u.State, u.Changes, u.ApprovalDue = planreport.StateUnchanged, nil, true },
		"unchanged and outputs":             func(u *planreport.Unit) { u.State, u.Changes, u.OutputsOnly = planreport.StateUnchanged, nil, true },
		"changed and no list":               func(u *planreport.Unit) { u.Changes = nil },
		"a list and only outputs":           func(u *planreport.Unit) { u.OutputsOnly = true },
		"approvers of only spaces":          func(u *planreport.Unit) { needApproval(u, "  ") },
		"no URL":                            func(u *planreport.Unit) { u.URL = "" },
		"script URL":                        func(u *planreport.Unit) { u.URL = "javascript:alert(1)" },
		"relative URL":                      func(u *planreport.Unit) { u.URL = "/changes/1" },
		"URL with a user":                   func(u *planreport.Unit) { u.URL = "https://ada@example.com/" },
		"long URL":                          func(u *planreport.Unit) { u.URL = "https://example.com/" + strings.Repeat("a", 2048) },
	} {
		u := unit("u1", planreport.StateChanged)
		change(&u)

		if _, err := planreport.New(commit, []planreport.Unit{u}); !errors.Is(err, planreport.ErrInvalid) {
			t.Errorf("%s: New = %v, want ErrInvalid", name, err)
		}
	}

	one := unit("u1", planreport.StateUnchanged)
	for name, err := range map[string]error{
		"IDs that differ in case": newErr(commit, unit("abc", planreport.StateUnchanged), unit("ABC", planreport.StateUnchanged)),
		"two of one ID":           newErr(commit, one, one),
		"a branch name":           newErr("main", one),
		"too many units":          newErr(commit, manyUnits(planreport.MaxUnits+1)...),
	} {
		if !errors.Is(err, planreport.ErrInvalid) {
			t.Errorf("%s: New = %v, want ErrInvalid", name, err)
		}
	}
}

func needApproval(u *planreport.Unit, by string) {
	u.State, u.Changes, u.Approvers = planreport.StateNeedsApproval, nil, by
}

func manyUnits(n int) []planreport.Unit {
	out := make([]planreport.Unit, 0, n)
	for i := range n {
		out = append(out, unit(fmt.Sprintf("u%04d", i), planreport.StateChanged))
	}

	return out
}

// TestZeroReportFails proves that a report that no constructor made never passes.
func TestZeroReportFails(t *testing.T) {
	t.Parallel()

	var r planreport.Report

	if s := r.Summary(); s.State != forge.StatusFailure {
		t.Errorf("Summary of the zero value = %+v, want a failure", s)
	}

	if got := r.Comment(); strings.Contains(got, "affected") {
		t.Errorf("the comment of the zero value is\n%s", got)
	}
}

// TestApprovers names the approvers in the check, and in code in the comment.
func TestApprovers(t *testing.T) {
	t.Parallel()

	one, two := unit("u1", planreport.StateNeedsApproval), unit("u2", planreport.StateNeedsApproval)
	one.Approvers = "@acme/admins #12"

	r := report(t, one, two)
	if s := r.Summary(); s.Description != "2 of 2 wait for a preview approval by @acme/admins #12 and others." {
		t.Errorf("Description = %q", s.Description)
	}

	got := r.Comment()
	n := strings.Count(got, "by <code><span>&#64;</span>acme/admins &#35;12</code>")
	if n != 2 || strings.Contains(got, "@") {
		t.Errorf("the approvers are %d times in code, want 2:\n%s", n, got)
	}

	three := unit("u3", planreport.StateNeedsApproval)
	three.Approvers = one.Approvers

	if s := report(t, one, two, three).Summary(); !strings.HasSuffix(s.Description, "and others.") {
		t.Errorf("Description of the approvers A, B, A = %q", s.Description)
	}

	one.Approvers, two.Approvers = strings.Repeat("a", 80), strings.Repeat("b", 80)
	if err := forge.ValidateStatus(report(t, one, two).Summary()); err != nil {
		t.Errorf("ValidateStatus: %v", err)
	}
}

// TestResourcesAreNeverHidden has a cell that says so when a list does not fit
// and when a plan changes no resource.
func TestResourcesAreNeverHidden(t *testing.T) {
	t.Parallel()

	long := unit("u1", planreport.StateChanged)
	long.Changes = []planreport.Change{
		{Address: strings.Repeat("|", 4096), Kind: reviewrequest.OperationCreate},
		{Address: "aws_db.prod", Kind: reviewrequest.OperationDelete},
	}

	if got := report(t, long).Comment(); !strings.Contains(got, "delete <code>aws&#95;db&#46;prod</code>") {
		t.Errorf("a long address hides the next one:\n%s", got)
	}

	if got := report(
		t,
		long,
	).Comment(); strings.Count(got, "&#124;") != 200 ||
		!strings.Contains(got, "&#124;&#46;&#46;&#46;&#124;") {
		t.Error("the long address is not cut")
	}

	if got := report(t, manyUnits(250)...).Comment(); strings.Contains(got, "| - |") ||
		!strings.Contains(got, "| 1 not shown. Open the details. |") {
		t.Error("a row with a change and no list does not say so")
	}

	outputs := unit("u1", planreport.StateChanged)
	outputs.Changes, outputs.OutputsOnly = nil, true

	got := report(t, outputs).Comment()
	if !strings.Contains(got, "| Changes | 0 | 0 | 0 | 0 | No resource changes |") {
		t.Errorf("the row of a plan that changes only an output is wrong:\n%s", got)
	}
}

// TestLongTextsKeepTheirEnd shows the end of a long address and of a long name, and
// a long name does not take the rows of others.
func TestLongTextsKeepTheirEnd(t *testing.T) {
	t.Parallel()

	const rows = 40

	units := make([]planreport.Unit, 0, rows)

	for i := range rows {
		u := unit(fmt.Sprintf("u%02d", i), planreport.StateFailed)
		if i < 7 {
			u.Name = strings.Repeat("@", 508) + "-end"
		}

		units = append(units, u)
	}

	if got := report(
		t,
		units...,
	).Comment(); strings.Count(got, "-end</code>") != 7 ||
		!strings.Contains(got, "acme/u39") {
		t.Error("a long name hides its end or another row")
	}

	u := unit("u1", planreport.StateChanged)
	u.Changes[0].Address = strings.Repeat("\u00e9", 300) + "x-db"

	if got := report(t, u).Comment(); !strings.Contains(got, "x-db</code>") || !utf8.ValidString(got) ||
		strings.Contains(got, "&#92;") {
		t.Errorf("the end of the address is not in the comment:\n%s", got)
	}
}

// TestWaitingUnitIsShown puts one unit that waits for an approval after more units
// than the table can show.
func TestWaitingUnitIsShown(t *testing.T) {
	t.Parallel()

	units := manyUnits(planreport.MaxUnits - 1)
	if got := report(
		t,
		append(units, unit("z1", planreport.StateNeedsApproval))...,
	).Comment(); !strings.Contains(
		got,
		"acme/z1",
	) {
		t.Error("the unit that waits is not in the table")
	}
}

// TestNewKeepsTheOrderOfTheCaller proves that New sorts a copy.
func TestNewKeepsTheOrderOfTheCaller(t *testing.T) {
	t.Parallel()

	units := []planreport.Unit{unit("u2", planreport.StateRunning), unit("u1", planreport.StateRunning)}
	report(t, units...)

	if units[0].ID != "u2" {
		t.Error("New sorted the slice of the caller")
	}
}

// TestReportKeepsItsOwnCopy changes the list of the caller after New.
func TestReportKeepsItsOwnCopy(t *testing.T) {
	t.Parallel()

	u := unit("u1", planreport.StateChanged)
	r := report(t, u)
	u.Changes[0].Address = "other"

	if strings.Contains(r.Comment(), "other") {
		t.Error("a change after New is in the report")
	}
}

func newErr(sha string, units ...planreport.Unit) error {
	_, err := planreport.New(sha, units)

	return err
}
