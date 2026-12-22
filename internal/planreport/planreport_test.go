package planreport_test

import (
	"errors"
	"fmt"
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
		ID: id, Name: "acme/" + id, State: state, Changes: nil, Approvers: "", ApprovalDue: false,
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
	long.Name = strings.Repeat("\u00e9", 256)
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
		"&lt;script&gt;", "a\n| b | c |", "a\r\nb", "a\u202eb", "a\u2028b", "a\x00b", "a\xffb", "$x$", "\"onclick=\"",
	} {
		u := unit("u1", planreport.StateChanged)
		u.Changes[0].Address = bad
		got := report(t, u).Comment()

		_, row, _ := strings.Cut(got, "<br>create <code>")
		cell, _, _ := strings.Cut(row, "</code></details>")

		if cell == "" || strings.ContainsAny(cell, "|`<>@[]*_~\\\"'$:.\n\r\u202e\u2028\x00") ||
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

	const inCode = "<code>&#64;acme/admins</code>"

	got := report(t, u).Comment()
	if n := strings.Count(got, "acme/admins"); n != 1 || !strings.Contains(got, inCode) {
		t.Errorf("the name is %d times in the comment, want one time in code:\n%s", n, got)
	}
}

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

	many := make([]planreport.Unit, 0, planreport.MaxUnits)
	for i := range planreport.MaxUnits {
		many = append(many, unit(fmt.Sprintf("u%04d", i), planreport.StateChanged))
	}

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
		"no ID":                        func(u *planreport.Unit) { u.ID = "" },
		"hostile ID":                   func(u *planreport.Unit) { u.ID = "a\nb" },
		"no name":                      func(u *planreport.Unit) { u.Name = "" },
		"long name":                    func(u *planreport.Unit) { u.Name = strings.Repeat("a", 513) },
		"hidden character":             func(u *planreport.Unit) { u.Name = "a\u202eb" },
		"no state":                     func(u *planreport.Unit) { u.State = "" },
		"unknown state":                func(u *planreport.Unit) { u.State = "good" },
		"changed, no list":             func(u *planreport.Unit) { u.Changes = nil },
		"failed and a list":            func(u *planreport.Unit) { u.State = planreport.StateFailed },
		"unknown kind":                 func(u *planreport.Unit) { u.Changes[0].Kind = "read" },
		"no address":                   func(u *planreport.Unit) { u.Changes[0].Address = "" },
		"long address":                 func(u *planreport.Unit) { u.Changes[0].Address = strings.Repeat("a", 4097) },
		"approvers of a plan that ran": func(u *planreport.Unit) { u.Approvers = approvers },
		"no approvers":                 func(u *planreport.Unit) { u.State, u.Changes = planreport.StateNeedsApproval, nil },
		"no URL":                       func(u *planreport.Unit) { u.URL = "" },
		"script URL":                   func(u *planreport.Unit) { u.URL = "javascript:alert(1)" },
		"relative URL":                 func(u *planreport.Unit) { u.URL = "/changes/1" },
		"URL with a user":              func(u *planreport.Unit) { u.URL = "https://ada@example.com/" },
		"long URL":                     func(u *planreport.Unit) { u.URL = "https://example.com/" + strings.Repeat("a", 2048) },
	} {
		u := unit("u1", planreport.StateChanged)
		change(&u)

		if _, err := planreport.New(commit, []planreport.Unit{u}); !errors.Is(err, planreport.ErrInvalid) {
			t.Errorf("%s: New = %v, want ErrInvalid", name, err)
		}
	}

	one := unit("u1", planreport.StateUnchanged)
	for name, err := range map[string]error{
		"two of one ID":  newErr(commit, one, one),
		"a branch name":  newErr("main", one),
		"too many units": newErr(commit, make([]planreport.Unit, planreport.MaxUnits+1)...),
	} {
		if !errors.Is(err, planreport.ErrInvalid) {
			t.Errorf("%s: New = %v, want ErrInvalid", name, err)
		}
	}
}

func newErr(sha string, units ...planreport.Unit) error {
	_, err := planreport.New(sha, units)

	return err
}
