package pulumi_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/audit"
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
	err     error
	creator string
	code    string
	status  stack.UpdateStatus
	// record is the ID of the decision record that the answer must name, when
	// the case has one.
	record string
}

// ends returns the reasons of the audit entries of f that record the end of an
// update by the server.
func ends(f updateFixture) []string {
	f.mem.mu.Lock()
	defer f.mem.mu.Unlock()

	out := make([]string, 0, len(f.mem.restores))

	for i := range f.mem.restores {
		if e := &f.mem.restores[i]; e.Outcome == audit.OutcomeSuccess &&
			strings.Contains(e.Reason, "the server ended update") {
			out = append(out, e.Reason)
		}
	}

	return out
}

// endTemplate is a template of the audit entry of the end of an update of f.
func endTemplate(f updateFixture) audit.Entry {
	return restoreTemplate(f.ref)
}

// checkEnd checks the status of the only update of f. An update that the server
// ended has a reason and one audit entry with its ID, and it never started.
func checkEnd(t *testing.T, f updateFixture, want stack.UpdateStatus) {
	t.Helper()

	ended := want == stack.StatusCanceled

	u, entries := storedUpdate(t, f), ends(f)
	if u.Status != want || !u.StartedAt.IsZero() || (u.EndReason != "") != ended {
		t.Fatalf("update = %+v, want %s and never started", u, want)
	}

	if (len(entries) == 1) != ended || ended && !strings.Contains(entries[0], u.ID.String()) {
		t.Fatalf("entries of the end = %q, want one with the ID of the update: %t", entries, ended)
	}
}

// TestUpdateStartWithAJobToken proves that a job token ends no update, also
// when it has the subject of the creator, and that it meets the gates for an
// update that ended too.
func TestUpdateStartWithAJobToken(t *testing.T) {
	t.Parallel()

	guard := newStateGuard("", refusal())
	f := jobFixture(t, guard)

	if status, body := sendStartWith(t, f, stack.KindUpdate, "tester", "job-1"); status != http.StatusForbidden {
		t.Fatalf("answer = %d %s, want 403", status, body)
	}

	checkEnd(t, f, stack.StatusNotStarted)

	u := storedUpdate(t, f)
	if _, err := f.updates.EndUnstarted(t.Context(), u.Ref, u.ID, "test", endTemplate(f)); err != nil {
		t.Fatalf("end: %v", err)
	}

	status, body := f.doUpdate(t,
		accessRequest(http.MethodPost, "/api/stacks/"+f.ref.String()+"/update/"+string(u.ID), `{}`))
	if status != http.StatusForbidden || len(guard.checks()) != 2 {
		t.Fatalf(
			"start of an ended update = %d %s after %d checks, want 403 after 2",
			status,
			body,
			len(guard.checks()),
		)
	}
}

// TestJobCannotStartPersonalUpdate checks ownership before the gates. The
// update and the job have the same subject.
func TestJobCannotStartPersonalUpdate(t *testing.T) {
	t.Parallel()

	guard := newStateGuard(gate.ResultAllow, nil)
	f := jobFixture(t, guard)
	status, body := sendStartOf(t, f, "tester")
	if status != http.StatusForbidden || len(guard.checks()) != 0 {
		t.Fatalf(
			"start of a personal update = %d %s after %d checks, want 403 before the gates",
			status,
			body,
			len(guard.checks()),
		)
	}

	checkEnd(t, f, stack.StatusNotStarted)
}

// TestUpdateStartRefusal proves that only a decision of the gates about the
// creator ends the update. Each other refusal leaves it, because the cause is
// the caller or an outage. No refusal starts it.
func TestUpdateStartRefusal(t *testing.T) {
	t.Parallel()

	refused := func(err error, record gate.RecordID) error {
		return &gate.RefusalError{Err: err, Record: record, Messages: []string{"Frozen."}, Job: nil}
	}

	for name, tc := range map[string]startRefusal{
		"a deny gate": {
			err: refused(gate.ErrDenied, "gdr-test"), creator: "tester", code: "gate.denied", status: stack.StatusCanceled,
			record: "gdr-test",
		},
		"a deny gate for another person": {
			err: refused(gate.ErrDenied, "gdr-test"), creator: "alice", code: "gate.denied", status: stack.StatusNotStarted,
			record: "",
		},
		"a deny gate and no known creator": {
			err: refused(gate.ErrDenied, "gdr-test"), creator: "", code: "gate.denied", status: stack.StatusNotStarted,
			record: "",
		},
		"an access limit": {
			err: refused(gate.ErrLimited, "gdr-test"), creator: "tester", code: "gate.limited", status: stack.StatusNotStarted,
			record: "",
		},
		"gates that could not decide": {
			err: refused(gate.ErrUnavailable, "gdr-test"), creator: "tester", code: "gate.unavailable",
			status: stack.StatusNotStarted, record: "",
		},
		"a gate in error": {
			err: refused(gate.ErrRuleFailed, "gdr-test"), creator: "tester", code: "gate.rule-failed",
			status: stack.StatusNotStarted, record: "",
		},
		"an access limit that cannot be evaluated": {
			err: refused(gate.ErrLimitPrincipal, "gdr-test"), creator: "tester", code: "gate.limit-principal",
			status: stack.StatusNotStarted, record: "",
		},
		"an engine that does not answer": {
			err: refused(gate.ErrNoAnswer, "gdr-test"), creator: "tester", code: "gate.unavailable",
			status: stack.StatusNotStarted, record: "",
		},
		"a decision with no record": {
			err: refused(gate.ErrDenied, ""), creator: "tester", code: "gate.denied", status: stack.StatusNotStarted,
			record: "",
		},
		"the job model": {
			err: refused(identity.ErrDenied, "gdr-test"), creator: "tester", code: "gate.denied",
			status: stack.StatusNotStarted, record: "",
		},
		"a guard that is down": {
			err: errGuardDown, creator: "tester", code: "gate.unavailable", status: stack.StatusNotStarted,
			record: "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := guardedFixture(t, newStateGuard("", tc.err))

			status, body := sendStartOf(t, f, tc.creator)
			if status != http.StatusForbidden || !strings.Contains(body, tc.code) || strings.Contains(body, `"token"`) {
				t.Fatalf("answer = %d %s, want 403 with %s and no lease", status, body, tc.code)
			}

			if tc.record != "" && !strings.Contains(body, tc.record) {
				t.Fatalf("answer = %s, want the decision record %s", body, tc.record)
			}

			checkEnd(t, f, tc.status)

			if n := deniedCount(f); n != 1 {
				t.Fatalf("denied entries = %d, want one", n)
			}
		})
	}
}

// TestUpdateStartAfterFailedEnd checks the gate refusal when the store cannot
// commit the end and its audit entry. The next start must ask the gates again.
func TestUpdateStartAfterFailedEnd(t *testing.T) {
	t.Parallel()

	guard := newStateGuard("", refusal())
	f := guardedFixture(t, guard)
	f.mem.failNextEntry.Store(true)

	status, body := sendStartOf(t, f, "tester")
	if status != http.StatusForbidden || !strings.Contains(body, "gate.denied") || strings.Contains(body, `"token"`) {
		t.Fatalf("first start = %d %s, want the gate refusal and no lease", status, body)
	}

	checkEnd(t, f, stack.StatusNotStarted)
	if f.mem.failNextEntry.Load() || len(ends(f)) != 0 || deniedCount(f) != 1 {
		t.Fatal("want one failed end, no entry of an end and one denied start")
	}

	if !strings.Contains(f.audit.logs.String(), "refused update not ended") {
		t.Fatal("missing warning for the failed end")
	}

	u := storedUpdate(t, f)
	path := "/api/stacks/" + f.ref.String() + "/update/" + string(u.ID)
	status, body = f.doUpdate(t, accessRequest(http.MethodPost, path, `{}`))
	if status != http.StatusForbidden || !strings.Contains(body, "gate.denied") || strings.Contains(body, `"token"`) {
		t.Fatalf("second start = %d %s, want the gate refusal and no lease", status, body)
	}

	checkEnd(t, f, stack.StatusCanceled)
	// The refusal limiter combines repeated denials but each start must check.
	if n := len(guard.checks()); n != 2 {
		t.Fatalf("gate checks = %d, want two", n)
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

	status, body := sendStartOf(t, f, "")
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

// TestUpdateStartLifetime starts an update 24 hours after its create. The answer
// names the code, the gates write no record, and the audit log has the refusal
// and the end. A job token does not end even its own expired update.
func TestUpdateStartLifetime(t *testing.T) {
	t.Parallel()

	guard := func() *stateGuard { return newStateGuard(gate.ResultAllow, nil) }

	t.Run("a person", func(t *testing.T) {
		t.Parallel()
		startExpired(t, guardedFixture(t, guard()), "", stack.StatusCanceled)
	})

	t.Run("a job token", func(t *testing.T) {
		t.Parallel()
		startExpired(t, jobFixture(t, guard()), "job-1", stack.StatusNotStarted)
	})

	t.Run("a machine access token", func(t *testing.T) {
		t.Parallel()

		f := newUpdateFixtureWithAuthenticator(t, allowAll(), machineAuthenticator{}, fixtureOptions{
			manual: nil, jobs: nil, checker: nil, limit: 0, cutoff: 0, replayer: nil,
			guard: guard(), placer: nil, placement: nil, gate: nil,
		})
		startExpired(t, f, "", stack.StatusNotStarted)
	})
}

// machineAuthenticator is tokenAuthenticator with a service principal whose
// credential is an access token.
type machineAuthenticator struct{}

func (machineAuthenticator) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	p, err := tokenAuthenticator{}.AuthenticateToken(ctx, token)
	p.Kind, p.Credential = identity.KindService, identity.CredentialAccessToken

	return p, err
}

// startExpired starts an update of f that waited too long and checks that the
// update has the status want after the refusal.
func startExpired(t *testing.T, f updateFixture, job string, want stack.UpdateStatus) {
	t.Helper()

	ctx := t.Context()
	if job != "" {
		ctx = stack.WithJob(ctx, job)
	}

	u, err := f.updates.Create(ctx, f.ref, stack.Plan{
		Kind: stack.KindUpdate, DryRun: false, CreatedBy: "alice", RestoredFrom: 0, GitHead: "", GateBasis: "",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	u.CreatedAt = u.CreatedAt.Add(-stack.StartLifetime)

	f.mem.mu.Lock()
	f.mem.updates[u.ID] = u
	f.mem.mu.Unlock()

	path := "/api/stacks/" + f.ref.String() + "/update/" + string(u.ID)
	status, body := f.doUpdate(t, accessRequest(http.MethodPost, path, `{}`))
	if status != http.StatusConflict || !strings.Contains(body, "update.expired") || strings.Contains(body, `"token"`) {
		t.Fatalf("answer = %d %s, want 409 with update.expired and no lease", status, body)
	}

	expiredAt := u.ExpiredAt().UTC().Format(time.RFC3339)
	checkExpiredText(t, body, expiredAt)
	checkEnd(t, f, want)

	if n := deniedCount(f); n != 1 {
		t.Errorf("denied entries = %d, want one", n)
	}

	if want == stack.StatusCanceled {
		checkExpiredEnd(t, f, path, expiredAt)
	}
}

// checkExpiredText checks that an answer names the reason, the expiry time and
// how to create a new update.
func checkExpiredText(t *testing.T, body, expiredAt string) {
	t.Helper()

	for _, want := range []string{
		"not started within 24 hours of its create", "expired at " + expiredAt, "run the command again",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("answer = %s, want %q", body, want)
		}
	}
}

// checkExpiredEnd checks that the end reason holds the expiry and that a second
// start shows the expiry and how to recreate the update.
func checkExpiredEnd(t *testing.T, f updateFixture, path, expiredAt string) {
	t.Helper()

	if !strings.Contains(storedUpdate(t, f).EndReason, expiredAt) {
		t.Errorf("end reason = %q, want the expiry %s", storedUpdate(t, f).EndReason, expiredAt)
	}

	status, body := f.doUpdate(t, accessRequest(http.MethodPost, path, `{}`))
	if status != http.StatusConflict || !strings.Contains(body, "run the command again") ||
		!strings.Contains(body, expiredAt) {
		t.Errorf("second start = %d %s, want 409 with the expiry and the command", status, body)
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

		status, body := sendStartOf(t, f, "")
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
		if status, body := sendStartOf(t, f, ""); status != http.StatusOK {
			t.Fatalf("answer = %d %s, want 200", status, body)
		}
	})
}

// TestUpdateStartRefusalNeedsTheStableCreator proves that a gate denial ends
// the update only when the caller has the same stable principal ID as the
// creator. A recycled subject with another ID, and an update with no stored
// stable ID, stay not started.
func TestUpdateStartRefusalNeedsTheStableCreator(t *testing.T) {
	t.Parallel()

	for name, storedID := range map[string]string{
		"a recycled subject with another stable ID": "prn-old",
		"an update with no stored stable ID":        "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			guard := newStateGuard("", refusal())
			guard.stableID = func(string) string { return "prn-new" }
			f := guardedFixture(t, guard)

			plan := stack.Plan{
				Kind: stack.KindUpdate, DryRun: false, CreatedBy: "tester", RestoredFrom: 0, GitHead: "",
				GateBasis: "",
			}.WithCreatedByPrincipalID(storedID)

			u, err := f.updates.Create(t.Context(), f.ref, plan)
			if err != nil {
				t.Fatalf("create: %v", err)
			}

			path := "/api/stacks/" + f.ref.String() + "/update/" + string(u.ID)
			status, body := f.doUpdate(t, accessRequest(http.MethodPost, path, `{}`))
			if status != http.StatusForbidden || !strings.Contains(body, "gate.denied") ||
				strings.Contains(body, `"token"`) {
				t.Fatalf("start = %d %s, want 403 with gate.denied and no lease", status, body)
			}

			checkEnd(t, f, stack.StatusNotStarted)

			if n := deniedCount(f); n != 1 {
				t.Errorf("denied entries = %d, want one", n)
			}
		})
	}
}

// TestCreateUpdateStoresTheStableCreatorID checks that a create that met the
// gates stores the stable ID of the caller's principal record with the update.
func TestCreateUpdateStoresTheStableCreatorID(t *testing.T) {
	t.Parallel()

	guard := newStateGuard(gate.ResultAllow, nil)
	f := guardedFixture(t, guard)

	if status, body := sendCreate(t, f, stack.KindUpdate); status != http.StatusOK {
		t.Fatalf("create = %d %s, want 200", status, body)
	}

	u := storedUpdate(t, f)
	if got := u.CreatedByPrincipalID(); got != "prn-tester" {
		t.Fatalf("CreatedByPrincipalID = %q, want %q", got, "prn-tester")
	}
}
