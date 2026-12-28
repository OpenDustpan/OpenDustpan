package profile_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// entryWant is what the audit entry of a refused write holds.
type entryWant struct {
	reason  string
	outcome audit.Outcome
	// version is the stored revision to look at, or empty.
	version string
}

// refusalEntries returns the entry of each case of refusalCases.
func refusalEntries() map[string]entryWant {
	const (
		failure, denied = audit.OutcomeFailure, audit.OutcomeDenied

		routing = "refused: a change of the routing or a new read needs profile:open"
		flag    = "refused: a change of a flag needs profile:manage"
		invalid = "refused: the document or one of its reads is not valid"
		limit   = "refused: the profile passes a limit"
		inUse   = "refused: the profile has attachments or another profile reads it"
		live    = "refused: the profile does not agree with the live profiles"
	)

	return map[string]entryWant{
		"create, a deep import":          {limit, failure, ""},
		"create, a read that is gone":    {invalid, failure, ""},
		"save, routing":                  {routing, denied, "1"},
		"save, a flag":                   {flag, denied, "1"},
		"save, the stored text":          {invalid, failure, "1"},
		"save, a cycle":                  {"refused: the imports make a cycle", failure, "1"},
		"save, a read that is gone":      {invalid, failure, "1"},
		"rollback, a read that is gone":  {invalid, failure, "1"},
		"rollback, routing":              {routing, denied, "1"},
		"rollback, a flag":               {flag, denied, "1"},
		"rollback, the stored text":      {invalid, failure, "1"},
		"rollback, an input":             {invalid, failure, "1"},
		"rollback, a source":             {"refused: a source of a login block needs unit:read-outputs", denied, "1"},
		"rollback, the size":             {limit, failure, "1"},
		"rollback, a sealed value":       {invalid, failure, "1"},
		"rollback, no stored source":     {invalid, failure, "1"},
		"tag, routing":                   {routing, denied, "2"},
		"tag, a flag":                    {flag, denied, "2"},
		"tag, the stored text before":    {invalid, failure, "1"},
		"tag, the stored text after":     {invalid, failure, "2"},
		"tag, an input":                  {invalid, failure, "2"},
		"retract, routing":               {routing, denied, "1"},
		"retract, the stored text":       {invalid, failure, "1"},
		"retract, an input":              {invalid, failure, "1"},
		"delete, in use":                 {inUse, failure, ""},
		"delete, in use since the check": {inUse, failure, ""},
		"restore, the name is in use":    {live, failure, ""},
		"restore, a read that is gone":   {live, failure, ""},
	}
}

// refusedEntries returns the audit entries of f that are no success, newest first.
func (f refusalFixture) refusedEntries(t *testing.T) []audit.Entry {
	t.Helper()

	l, err := f.store.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	return slices.DeleteFunc(l.Entries, func(e audit.Entry) bool { return e.Outcome == audit.OutcomeSuccess })
}

// TestRefusalReasonHasNoName sends each refused write as a caller with profile:read and
// as one without it. Each one writes one entry with the fixed reason of its class, the
// ID of the profile and the revision to look at. No entry has a stored name of the
// document, because a reader of the audit log can lack profile:read.
func TestRefusalReasonHasNoName(t *testing.T) {
	t.Parallel()

	wants := refusalEntries()

	for name, tc := range refusalCases() {
		for _, actions := range [][]identity.Action{tc.actions, append([]identity.Action{read}, tc.actions...)} {
			t.Run(name+" "+holder(actions...), func(t *testing.T) {
				t.Parallel()

				f := newRefusalFixture(t)
				r := tc.call(t, f)
				before := len(f.refusedEntries(t))

				r.token = holder(actions...)
				if got := f.do(t, r); got.code < http.StatusBadRequest {
					t.Fatalf("answer = %d %s, want a refusal", got.code, got.body)
				}

				entries := f.refusedEntries(t)
				if len(entries)-before != 1 {
					t.Fatalf("new entries = %d, want 1", len(entries)-before)
				}

				checkRefusalEntry(t, &entries[0], wants[name], tc.names)
			})
		}
	}
}

// checkRefusalEntry checks that e is want and has none of names.
func checkRefusalEntry(t *testing.T, e *audit.Entry, want entryWant, names []string) {
	t.Helper()

	if got := (entryWant{e.Reason, e.Outcome, e.Version}); got != want {
		t.Errorf("entry = %+v, want %+v", got, want)
	}

	if !strings.HasPrefix(e.ObjectID, "prf-") {
		t.Errorf("object ID = %q, want the ID of the profile", e.ObjectID)
	}

	for _, hidden := range names {
		if text := fmt.Sprintf("%+v", *e); strings.Contains(text, hidden) {
			t.Errorf("entry = %s, want no %q", text, hidden)
		}
	}
}

// TestRefusedDeleteKeepsTheGivenReason refuses a delete with a reason. The entry says why
// the server refused, and keeps the text of the person as a change.
func TestRefusedDeleteKeepsTheGivenReason(t *testing.T) {
	t.Parallel()

	f := newRefusalFixture(t)
	r := deleteInUse(t, f)
	r.token = holder(manage)
	r.target += "?reason=no+longer+used"

	f.do(t, r)

	e := f.refusedEntries(t)[0]
	if !slices.ContainsFunc(e.Changes, func(c audit.Change) bool {
		return c.Key == "given reason" && c.New == "no longer used"
	}) || !strings.HasPrefix(e.Reason, "refused: ") {
		t.Errorf("entry = %+v, want both reasons", e)
	}
}

// TestHostileGivenReasonIsRefused sends a delete and a restore that the server refuses,
// each with a reason that an entry cannot hold. The answer is 400 for the reason, and no
// entry has the text.
func TestHostileGivenReasonIsRefused(t *testing.T) {
	t.Parallel()

	for name, reason := range map[string]string{
		"too long": strings.Repeat("x", audit.MaxReasonLen+1), "line break": "hidden\nb",
		"escape": "hidden\x1b[2J", "text direction": "hidden\u202eb",
	} {
		for route, call := range map[string]func(*testing.T, refusalFixture) request{
			"delete": deleteInUse, "restore": restoreNameInUse,
		} {
			t.Run(name+" "+route, func(t *testing.T) {
				t.Parallel()

				f := newRefusalFixture(t)
				r := call(t, f)
				r.token = holder(manage)
				r.target += "?reason=" + url.QueryEscape(reason)

				if got := f.do(t, r); got.code != http.StatusBadRequest {
					t.Errorf("answer = %d %s, want 400", got.code, got.body)
				}

				if entries := f.refusedEntries(t); len(entries) != 0 {
					t.Errorf("entries = %+v, want none", entries)
				}
			})
		}
	}
}
