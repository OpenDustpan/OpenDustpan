package pulumi_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// storedUpdate returns the only update in the store of f.
func storedUpdate(t *testing.T, f updateFixture) stack.Update {
	t.Helper()

	f.mem.mu.Lock()
	defer f.mem.mu.Unlock()

	if len(f.mem.updates) != 1 {
		t.Fatalf("updates = %d, want one", len(f.mem.updates))
	}

	return f.mem.updates[slices.Collect(maps.Keys(f.mem.updates))[0]]
}

// startRefusal is one refusal of the guard at a start, and what the update is
// after it.
type startRefusal struct {
	err    error
	code   string
	status stack.UpdateStatus
}

// TestUpdateStartRefusal proves that only a decision of the gates ends the
// update. Each other refusal leaves it, because the cause is the caller or an
// outage. No refusal starts it.
func TestUpdateStartRefusal(t *testing.T) {
	t.Parallel()

	refused := func(err error, record gate.RecordID) error {
		return &gate.RefusalError{Err: err, Record: record, Messages: []string{"Frozen."}, Job: nil}
	}

	for name, tc := range map[string]startRefusal{
		"a deny gate": {err: refused(gate.ErrDenied, "gdr-test"), code: "gate.denied", status: stack.StatusCanceled},
		"an access limit": {
			err: refused(gate.ErrLimited, "gdr-test"), code: "gate.limited", status: stack.StatusNotStarted,
		},
		"gates that could not decide": {
			err: refused(gate.ErrUnavailable, "gdr-test"), code: "gate.unavailable", status: stack.StatusNotStarted,
		},
		"a decision with no record": {
			err: refused(gate.ErrDenied, ""), code: "gate.denied", status: stack.StatusNotStarted,
		},
		"the job model": {
			err: refused(identity.ErrDenied, "gdr-test"), code: "gate.denied", status: stack.StatusNotStarted,
		},
		"a guard that is down": {err: errGuardDown, code: "gate.unavailable", status: stack.StatusNotStarted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := guardedFixture(t, newStateGuard("", tc.err))

			status, body := sendStart(t, f, stack.KindUpdate)
			if status != http.StatusForbidden || !strings.Contains(body, tc.code) || strings.Contains(body, `"token"`) {
				t.Fatalf("answer = %d %s, want 403 with %s and no lease", status, body, tc.code)
			}

			u := storedUpdate(t, f)
			if u.Status != tc.status || !u.StartedAt.IsZero() ||
				(u.EndReason != "") != (tc.status == stack.StatusCanceled) {
				t.Fatalf("update = %+v, want %s and never started", u, tc.status)
			}

			if n := deniedCount(f); n != 1 {
				t.Fatalf("denied entries = %d, want one", n)
			}
		})
	}
}

// TestUpdateStartChecksAgainWhenTheGatesMove changes the gates after the check
// of a start. The handler checks again, three times at most, and then answers
// 503 and leaves the update.
func TestUpdateStartChecksAgainWhenTheGatesMove(t *testing.T) {
	t.Parallel()

	for _, tc := range []movedGates{
		{moved: 0, checks: 1, status: http.StatusOK, denied: 0, want: stack.StatusRunning},
		{moved: 2, checks: 3, status: http.StatusOK, denied: 0, want: stack.StatusRunning},
		{moved: 3, checks: 3, status: http.StatusServiceUnavailable, denied: 1, want: stack.StatusNotStarted},
	} {
		t.Run(fmt.Sprintf("%d changes", tc.moved), func(t *testing.T) {
			t.Parallel()
			tc.check(t)
		})
	}
}

// movedGates is one count of changes of the gates during a start, and what the
// start does.
type movedGates struct {
	moved, checks, status, denied int
	want                          stack.UpdateStatus
}

func (tc movedGates) check(t *testing.T) {
	t.Helper()

	guard := newStateGuard(gate.ResultAllow, nil)
	f := guardedFixture(t, guard)
	f.mem.gatesMoved = tc.moved

	status, body := sendStart(t, f, stack.KindUpdate)
	if status != tc.status || len(guard.checks()) != tc.checks {
		t.Fatalf("answer = %d %s after %d checks, want %d after %d",
			status, body, len(guard.checks()), tc.status, tc.checks)
	}

	if tc.status != http.StatusOK && !strings.Contains(body, "gate.unavailable") {
		t.Errorf("body = %s, want the code gate.unavailable", body)
	}

	if u := storedUpdate(t, f); u.Status != tc.want || deniedCount(f) != tc.denied {
		t.Errorf(
			"status = %s with %d denied entries, want %s with %d",
			u.Status,
			deniedCount(f),
			tc.want,
			tc.denied,
		)
	}

	want := slices.Repeat([]string{guard.decision.Revision}, tc.checks)
	if want[0] == "" || !slices.Equal(f.mem.revisions, want) {
		t.Errorf("revisions of the starts = %q, want the ones of the checks, %q", f.mem.revisions, want)
	}
}

// TestUpdateStartWithNoRevision gives a guard that allows the start and names
// no revision. The store compares nothing for an empty revision, so the start
// is refused. A server with the gates off starts the update.
func TestUpdateStartWithNoRevision(t *testing.T) {
	t.Parallel()

	t.Run("a guard", func(t *testing.T) {
		t.Parallel()

		guard := newStateGuard(gate.ResultAllow, nil)
		guard.decision.Revision = ""
		f := guardedFixture(t, guard)

		status, body := sendStart(t, f, stack.KindUpdate)
		if status != http.StatusForbidden || !strings.Contains(body, "gate.unavailable") {
			t.Fatalf("answer = %d %s, want 403 with gate.unavailable", status, body)
		}

		if u := storedUpdate(t, f); u.Status != stack.StatusNotStarted || len(f.mem.revisions) != 0 {
			t.Fatalf("update = %+v after %d starts, want no start", u, len(f.mem.revisions))
		}
	})

	t.Run("the gates are off", func(t *testing.T) {
		t.Parallel()

		f := guardedFixture(t, stategate.Off("test"))
		if status, body := sendStart(t, f, stack.KindUpdate); status != http.StatusOK {
			t.Fatalf("answer = %d %s, want 200", status, body)
		}
	})
}
