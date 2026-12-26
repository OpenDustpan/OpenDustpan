package job_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// A manual fire without a version must still find a job from before the
// upgrade. Even a zero-length field adds three bytes ("0:;") to the hash input.
func TestManualFireCompatibility(t *testing.T) {
	t.Parallel()

	const (
		manual = `trigger:trg-1:manual:"user:ada":1792584000`
		scoped = "k1:4854dc6adaa96b4a062ac3a20dd78fc39e86884ca49e53671cce088543c55745"
		hash   = "r1:bd416b9c866ca4e0f701e827a2733fdd904ffc8fc94167f96768b7078c41589c"
	)

	withStarter := func(cfg *job.ServiceConfig, _ *rig) {
		cfg.Principals = &fakePrincipalIDs{id: "prn-ada", err: nil, asked: nil}
	}
	r := newRig(t, withStarter)
	actor := actorOf("user:ada")
	key := trigger.ManualKey("trg-1", actor.Principal.Subject, r.now.Add(37*time.Second))
	if key != manual {
		t.Errorf("ManualKey = %q, want %q", key, manual)
	}

	// As in a manual plan, leave Source empty for the job service to resolve.
	req := r.plan(key)
	req.Executor = job.ExecutorRunner
	req.Location.Repository, req.Location.Ref = "acme/infra", "main"
	req.Reason = "trigger trg-1 (follows): manual: check drift"
	req.Trigger = &job.TriggerRef{ID: "trg-1", Saver: "user:grace"}

	first, err := r.svc.Start(t.Context(), actor, req)
	if err != nil {
		t.Fatal(err)
	}

	checkStartTrigger(t, nil, req.Trigger, first.Trigger)
	checkManualIdentity(t, &first)

	if first.IdempotencyKey != scoped || first.RequestHash != hash {
		t.Errorf("stored key and hash = %q, %q, want %q, %q", first.IdempotencyKey, first.RequestHash, scoped, hash)
	}

	// Load the old key and hash independently of the current start. A new
	// job must get a different ID even if the lookup misses the old key.
	retry := newRig(t, withStarter, func(cfg *job.ServiceConfig, _ *rig) {
		cfg.NewID = func() job.ID { return "job-retry" }
	})
	first.IdempotencyKey, first.RequestHash = scoped, hash
	retry.store.jobs[first.ID] = first
	retry.store.keys[scoped] = first

	got, created, err := retry.svc.StartOnce(t.Context(), actor, req)
	if err != nil || created || got.ID != first.ID || len(retry.store.jobs) != 1 {
		t.Fatalf("replay = %q, created %t, error %v, jobs %d, want only %q", got.ID, created, err,
			len(retry.store.jobs), first.ID)
	}

	checkManualIdentity(t, &got)
}

func checkManualIdentity(t *testing.T, j *job.Job) {
	t.Helper()

	if j.Source != job.SourceAPI || j.StartedBy != "user:ada" || j.StartedByID != "prn-ada" ||
		j.Spec.Unit.UnitID() != "unt-web" {
		t.Errorf("source = %q, starter = %q (%q), unit = %q, want api, user:ada (prn-ada), unt-web",
			j.Source, j.StartedBy, j.StartedByID, j.Spec.Unit.UnitID())
	}
}
