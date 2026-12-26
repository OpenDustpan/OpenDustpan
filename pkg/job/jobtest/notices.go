package jobtest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// noticeSecret stands for a secret in the text of a failure. No notification
// may hold it.
const noticeSecret = "jobtest-notice-secret"

// noticeCases are the cases of the notifications of a job. They need the
// outbox of the database.
func noticeCases() []suiteCase {
	return []suiteCase{
		{"notices: the first claim gives one job.started, and a takeover gives none", testNoticeStartedOnce},
		{"notices: a create that waits for approval gives job.awaiting-approval", testNoticeAwaitingAtCreate},
		{"notices: each wait for approval gives its own notification", testNoticeEachWait},
		{"notices: a wait for a shorter window gives one notification", testNoticeWindow},
		{"notices: each end of a job gives the notification of its state", testNoticeEnds},
		{"notices: a reason with a secret is in no field", testNoticeHoldsNoReason},
		{"notices: a change that rolls back leaves none", testNoticeRollsBack},
		{"notices: a stale fence leaves none", testNoticeStaleFence},
		{"notices: a notification stays in the scope of the namespace of the job", testNoticeScope},
	}
}

// noticeStateCases are the cases that also need a state version.
func noticeStateCases() []suiteCase {
	return []suiteCase{
		{"notices: the state version that closes a job gives job.succeeded", testNoticeStateClose},
	}
}

// noticeReadLimit is more than the notifications of one case.
const noticeReadLimit = 100

// notices returns the notifications of the live namespace ns, oldest first.
func notices(t *testing.T, h Harness, ns namespace.Name) []notify.Notification {
	t.Helper()

	scopes, err := h.Outbox.Scopes(t.Context(), "jobtest")
	if err != nil {
		t.Fatalf("Scopes = %v", err)
	}

	for _, s := range scopes {
		if s.IsServer() || s.Name() != ns {
			continue
		}

		got, afterErr := h.Outbox.After(t.Context(), s, 0, noticeReadLimit)
		if afterErr != nil {
			t.Fatalf("After = %v", afterErr)
		}

		return got
	}

	return nil
}

// runNoticeCases runs the cases of the notifications on a harness whose store
// keeps them. A harness with no outbox runs none.
func runNoticeCases(t *testing.T, newHarness Factory) {
	t.Helper()

	h := newHarness(t)
	if h.Outbox == nil {
		return
	}

	runCases(t, newHarness, noticeCases())

	if h.WriteState != nil {
		runCases(t, newHarness, noticeStateCases())
	}
}

// assertNotices fails t unless the notifications of ns have the types want, in
// order.
func assertNotices(t *testing.T, h Harness, ns namespace.Name, want ...notify.Type) []notify.Notification {
	t.Helper()

	all := notices(t, h, ns)

	got := make([]notify.Type, len(all))
	for i := range all {
		got[i] = all[i].Type
	}

	if !slices.Equal(got, want) {
		t.Fatalf("notifications of %s = %v, want %v", ns, got, want)
	}

	return all
}

// lastNotice is assertNotices for the namespace acme, and returns the last of
// the notifications.
func lastNotice(t *testing.T, h Harness, want ...notify.Type) notify.Notification {
	t.Helper()

	var none notify.Notification

	all := assertNotices(t, h, "acme", want...)
	if len(all) == 0 {
		t.Fatal("notifications of acme = none, want at least one")

		return none
	}

	return all[len(all)-1]
}

func testNoticeStartedOnce(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := runApplyPhase(t, h, f)
	assertNotices(t, h, "acme")

	first := claimOp(t, h, "runner-1", job.RunnerKind(j.Spec.Pool), longRenew)
	j = claimed(t, h, f, &j, "runner-1")

	n := lastNotice(t, h, notify.JobStarted)
	if n.Object != f.unit.String() || n.ObjectID != f.unit.UnitID() || n.Severity != notify.SeverityInfo ||
		n.Subject != "al" || n.Attributes["job.id"] != string(j.ID) || n.Attributes["job.state"] != "running" ||
		n.Attributes["job.operation"] != string(job.OperationRefresh) || n.Attributes["job.started-by"] != "al" {
		t.Fatalf("notification = %+v, want the started job %s on %s", n, j.ID, f.unit)
	}

	shortenOp(t, h, first.Claim)
	claimAfterExpiry(t, h, "runner-2", job.RunnerKind(j.Spec.Pool))
	j = claimed(t, h, f, &j, "runner-2")

	// A release and a new claim enter the running state a second time.
	j = apply(t, h, f, change(&j, job.EventRelease))
	claimed(t, h, f, &j, "runner-3")
	assertNotices(t, h, "acme", notify.JobStarted)
}

func testNoticeAwaitingAtCreate(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	j := newJob(f.unit, job.OperationRefresh, "")
	j.State = job.StateAwaitingApproval
	j.Agent = "agent-7"
	stored := create(t, h, f, j, nil)

	n := lastNotice(t, h, notify.JobAwaitingApproval)
	if n.Severity != notify.SeverityWarning || n.Attributes["job.agent"] != "agent-7" ||
		!strings.Contains(n.Summary, string(stored.ID)) || !strings.Contains(n.Summary, "waits for approval") {
		t.Fatalf("notification = %+v, want job %s that waits for approval", n, stored.ID)
	}
}

func testNoticeEachWait(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	j = apply(t, h, f, change(&j, job.EventNeedApproval))
	j = apply(t, h, f, change(&j, job.EventApprovalRecorded))
	assertNotices(t, h, "acme", notify.JobAwaitingApproval)

	j = apply(t, h, f, change(&j, job.EventApproved))
	apply(t, h, f, change(&j, job.EventNeedApproval))
	assertNotices(t, h, "acme", notify.JobAwaitingApproval, notify.JobAwaitingApproval)
}

// testNoticeWindow checks that a job that a shorter window stops writes one
// notification of its wait. The next run, which changes nothing, and the
// dispatch after the setting goes off write none: the first claim gives
// job.started.
func testNoticeWindow(t *testing.T, h Harness) {
	t.Helper()

	id := queuedWithStep(t, h, shortWindow*time.Second+time.Minute)
	assertNotices(t, h, "acme")

	wait := windowRun{fresh: true, gated: 1, opened: 0, dispatched: 0, state: job.StateAwaitingApproval}
	checkWindowRun(t, h, id, wait)
	assertNotices(t, h, "acme", notify.JobAwaitingApproval)

	wait.gated = 0
	checkWindowRun(t, h, id, wait)
	assertNotices(t, h, "acme", notify.JobAwaitingApproval)

	checkWindowRun(t, h, id, windowRun{fresh: false, gated: 0, opened: 1, dispatched: 1, state: job.StateDispatched})
	assertNotices(t, h, "acme", notify.JobAwaitingApproval)
}

func testNoticeEnds(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	var want []notify.Type

	for _, c := range []struct {
		events []job.Event
		want   []notify.Type
	}{
		{[]job.Event{job.EventCancel}, []notify.Type{notify.JobCanceled}},
		{[]job.Event{job.EventExpire}, []notify.Type{notify.JobExpired}},
		{[]job.Event{job.EventPhaseFailed}, []notify.Type{notify.JobFailed}},
		{
			[]job.Event{job.EventNeedApproval, job.EventRejected},
			[]notify.Type{notify.JobAwaitingApproval, notify.JobRejected},
		},
		{[]job.Event{job.EventDispatch, job.EventBlocked}, []notify.Type{notify.JobBlocked}},
		{
			[]job.Event{job.EventDispatch, job.EventClaim, job.EventLastPhaseDone},
			[]notify.Type{notify.JobStarted, notify.JobSucceeded},
		},
	} {
		j := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

		for _, ev := range c.events {
			next := change(&j, ev)
			if ev == job.EventDispatch {
				next = dispatch(&j)
			}

			j = apply(t, h, f, next)
		}

		want = append(want, c.want...)

		if last := lastNotice(t, h, want...); last.Attributes["job.id"] != string(j.ID) ||
			last.Attributes["job.state"] != string(j.State) {
			t.Fatalf("last notification = %+v, want job %s in state %s", last, j.ID, j.State)
		}
	}
}

func testNoticeHoldsNoReason(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	c := change(&j, job.EventPhaseFailed)
	c.Reason = "the tool printed " + noticeSecret

	if failed := apply(t, h, f, c); !strings.Contains(failed.Reason, noticeSecret) {
		t.Fatalf("reason of the job = %q, want the text of the failure", failed.Reason)
	}

	n := lastNotice(t, h, notify.JobFailed)
	if strings.Contains(fmt.Sprintf("%+v", n), noticeSecret) {
		t.Fatalf("the notification holds the reason of the job: %+v", n)
	}
}

func testNoticeRollsBack(t *testing.T, h Harness) {
	t.Helper()

	if h.FailAudit == nil {
		t.Skip("the harness cannot make the audit append fail")
	}

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	h.FailAudit(t)

	_, err := h.Jobs.Apply(t.Context(), change(&j, job.EventCancel), f.fence,
		[]audit.Entry{entry(f.unit, job.ActionJobRead)})
	if err == nil {
		t.Fatal("Apply with a failing audit append = nil, want an error")
	}

	assertNotices(t, h, "acme")
}

func testNoticeStaleFence(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	if _, err := h.Domain.BumpFence(t.Context(), f.fence); err != nil {
		t.Fatalf("BumpFence = %v", err)
	}

	if _, err := h.Jobs.Apply(t.Context(), change(&j, job.EventCancel), f.fence, nil); err == nil {
		t.Fatal("Apply with a stale fence = nil, want an error")
	}

	assertNotices(t, h, "acme")
}

func testNoticeScope(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	if _, err := h.Domain.CreateNamespace(t.Context(), "other"); err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	j := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	apply(t, h, f, change(&j, job.EventCancel))

	assertNotices(t, h, "acme", notify.JobCanceled)
	assertNotices(t, h, "other")
}

func testNoticeStateClose(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := deliver(t, h, f, f.unit, job.DeliveryDirectPush)
	before := len(notices(t, h, "acme"))

	writeState(t, h, f, true)
	assertState(t, h, j.ID, job.StateSucceeded)

	all := notices(t, h, "acme")
	if len(all) != before+1 {
		t.Fatalf("the close gave %d notifications, want 1", len(all)-before)
	}

	if n := all[before]; n.Type != notify.JobSucceeded || n.Attributes["job.id"] != string(j.ID) ||
		n.Subject != history.ServerSubject {
		t.Fatalf("notification = %+v, want job.succeeded of %s by the server", n, j.ID)
	}
}
