package job_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

var errDispatchBroken = errors.New("the dispatch is broken")

// recordingDispatcher holds the jobs of the calls of DispatchQueued.
type recordingDispatcher struct {
	asked []job.ID
}

// DispatchQueued stands for Reconciler.DispatchQueued.
func (d *recordingDispatcher) DispatchQueued(id job.ID) error {
	d.asked = append(d.asked, id)

	return nil
}

// dispatchRig is approveRig with the dispatch d.
func dispatchRig(t *testing.T, d func(job.ID) error, opts ...rigOption) *rig {
	t.Helper()

	return newRig(t, append(opts, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Approvers, cfg.DispatchQueued = openPolicy(), d

		for _, action := range []identity.Action{job.ActionJobRead, job.ActionJobApprove, job.ActionJobCancel} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}
	})...)
}

// TestApprovalDispatchesTheJob proves that the approval that opens the last gate
// asks for the dispatch of the job, and that no other verdict does.
func TestApprovalDispatchesTheJob(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		before  []job.Approval
		verdict job.Verdict
		want    []job.ID
	}{
		{"the last approval", []job.Approval{approvedBy("bob")}, job.VerdictApprove, []job.ID{approveID}},
		{"one approval of two", nil, job.VerdictApprove, nil},
		{"a rejection", []job.Approval{approvedBy("bob")}, job.VerdictReject, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d := new(recordingDispatcher)
			r := dispatchRig(t, d.DispatchQueued)
			r.seed(func(j *job.Job) { j.Phases[1].Approvals = tt.before })

			_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, tt.verdict, r.binding(), "no")
			if err != nil {
				t.Fatalf("Approve = %v", err)
			}

			if !slices.Equal(d.asked, tt.want) {
				t.Fatalf("dispatches = %v, want %v", d.asked, tt.want)
			}
		})
	}
}

// TestApprovalStandsWhenTheDispatchFails proves that a failed dispatch does not
// fail the stored approval, and that a service with no dispatch approves.
func TestApprovalStandsWhenTheDispatchFails(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		d    func(job.ID) error
	}{
		{"a failed dispatch", func(job.ID) error { return errDispatchBroken }},
		{"no dispatch", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := dispatchRig(t, tt.d)
			r.seed(func(j *job.Job) { j.Phases[1].Approvals = []job.Approval{approvedBy("bob")} })

			_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")
			if err != nil || len(r.store.applies) != 1 {
				t.Fatalf("Approve = %v with %d changes, want one stored approval", err, len(r.store.applies))
			}
		})
	}
}

// Get implements job.Store. It knows the queued job only.
func (s *queuedStore) Get(_ context.Context, id job.ID) (job.Job, error) {
	if id != s.queued.ID {
		return job.Job{}, job.ErrNotFound
	}

	return s.queued, nil
}

// releaseFreezes returns a freeze of acme that is active at freezeTestNow.
func releaseFreezes() []job.Freeze {
	return []job.Freeze{{
		ID: "frz-1", Namespace: "acme", Reason: "release week", StartsAt: freezeTestNow().Add(-time.Hour),
		EndsAt: time.Time{}, CreatedBy: "bo", EndedBy: "",
	}}
}

// dispatchReconciler returns a Reconciler over s with recheck and the freezes.
func dispatchReconciler(
	t *testing.T, s *queuedStore, recheck func(context.Context, *job.Job) (job.Decision, error), freezes []job.Freeze,
) *job.Reconciler {
	t.Helper()

	store := defaultsFixture(s)
	store.freezes = freezes

	r, err := job.NewReconciler(reconcilerConfig(func(c *job.ReconcilerConfig) {
		c.Store, c.Namespaces, c.Recheck, c.Now = store, acmeNamespaces{}, recheck, freezeTestNow
	}))
	if err != nil {
		t.Fatal(err)
	}

	return r
}

// TestDispatchQueuedKeepsTheChecks proves that the dispatch of one job makes the
// checks of a reconcile run, and that it leaves a job alone that is not queued.
func TestDispatchQueuedKeepsTheChecks(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name    string
		state   job.State
		missing bool
		recheck func(context.Context, *job.Job) (job.Decision, error)
		freezes []job.Freeze
		applied int32
		denied  int
		held    int
	}{
		{"a queued job", job.StateQueued, false, noDefaults, nil, 1, 0, 0},
		{"a job that runs", job.StateRunning, false, noDefaults, nil, 0, 0, 0},
		{"a job that waits for approval", job.StateAwaitingApproval, false, noDefaults, nil, 0, 0, 0},
		{"a job that ended", job.StateSucceeded, false, noDefaults, nil, 0, 0, 0},
		{"a job that is not there", job.StateQueued, true, noDefaults, nil, 0, 0, 0},
		{"a freeze", job.StateQueued, false, noDefaults, releaseFreezes(), 0, 1, 0},
		{"no recheck", job.StateQueued, false, nil, nil, 0, 0, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := new(queuedStore)
			s.queued = *newFreezeJob(unit.WithUnitID("unt-abc"))
			s.queued.State = tt.state
			s.queued.Phases[s.queued.Current].Approvals = []job.Approval{approvedBy("bob"), approvedBy("carol")}

			id := s.queued.ID
			if tt.missing {
				id = "job-other"
			}

			err := dispatchReconciler(t, s, tt.recheck, tt.freezes).DispatchQueued(t.Context(), id)
			if errors.Is(err, job.ErrNotFound) != tt.missing || (err != nil && !tt.missing) {
				t.Fatalf("DispatchQueued = %v, want ErrNotFound %v", err, tt.missing)
			}

			if s.applied.Load() != tt.applied || len(s.denied) != tt.denied || len(s.held) != tt.held {
				t.Fatalf("changes %d, denials %d, holds %d; want %d, %d, %d",
					s.applied.Load(), len(s.denied), len(s.held), tt.applied, tt.denied, tt.held)
			}

			wantApprovalCause(t, slices.Concat(s.entries, s.denied, s.held))
		})
	}
}

// wantApprovalCause fails the test when an entry does not say that an approval caused
// the change.
func wantApprovalCause(t *testing.T, entries []audit.Entry) {
	t.Helper()

	for i := range entries {
		if !strings.HasSuffix(entries[i].Reason, "; an approval or confirmation opened the last gate") {
			t.Fatalf("reason = %q, want the approval as the cause", entries[i].Reason)
		}

		if got := changeOf(&entries[i], "approvedBy"); got != "carol" {
			t.Fatalf("approvedBy = %q, want the last approver", got)
		}

		gate, at := changeOf(&entries[i], "gate"), changeOf(&entries[i], "approvedAt")
		if gate != "approval" || at == "" {
			t.Fatalf("gate = %q and approvedAt = %q, want both of the last approval", gate, at)
		}
	}
}

// changeOf returns the new value of the change key of e, or empty.
func changeOf(e *audit.Entry, key string) string {
	for i := range e.Changes {
		if e.Changes[i].Key == key {
			return e.Changes[i].New
		}
	}

	return ""
}

// TestDispatchAlwaysHasAValidEntry proves that no stored text makes the entry of a
// dispatch at an approval invalid: the store refuses such an entry, and then a refusal
// has no record.
func TestDispatchAlwaysHasAValidEntry(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name     string
		approver []job.Approval
		freeze   string
		want     string
	}{
		{"no approval", nil, "frz-1", ""},
		{"a line break in the subject", []job.Approval{approvedBy("carol\nroot")}, "frz-1", ""},
		{"a subject that is no text", []job.Approval{approvedBy("\xff")}, "frz-1", ""},
		{"a long subject", []job.Approval{approvedBy(strings.Repeat("c", audit.MaxReasonLen+1))}, "frz-1", ""},
		{"a long freeze", []job.Approval{approvedBy("carol")}, strings.Repeat("f", audit.MaxReasonLen), "carol"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := new(queuedStore)
			s.queued = *newFreezeJob(unit.WithUnitID("unt-abc"))
			s.queued.State = job.StateQueued
			s.queued.Phases[s.queued.Current].Approvals = tt.approver

			freezes := releaseFreezes()
			freezes[0].ID = tt.freeze

			err := dispatchReconciler(t, s, noDefaults, freezes).DispatchQueued(t.Context(), s.queued.ID)
			if err != nil {
				t.Fatalf("DispatchQueued = %v", err)
			}

			if len(s.denied) != 1 {
				t.Fatalf("denials = %d, want 1", len(s.denied))
			}

			if err := s.denied[0].Validate(); err != nil {
				t.Fatalf("the entry is not valid: %v", err)
			}

			if got := changeOf(&s.denied[0], "approvedBy"); got != tt.want {
				t.Fatalf("approvedBy = %q, want %q", got, tt.want)
			}
		})
	}
}
