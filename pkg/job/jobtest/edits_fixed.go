package jobtest

import (
	"reflect"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// testEditsNeverChange sends write-back jobs through their events and reads the
// specification after each one. A Change has no field for the edits. An approval
// belongs to its job, so it covers the edits that the person saw.
func testEditsNeverChange(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	want := newWriteBack(f.unit, job.DeliveryReviewRequest).Spec

	check := func(step string, id job.ID) {
		if got := jobOf(t, h, id).Spec; !reflect.DeepEqual(got, want) {
			t.Errorf("specification after %s = %+v, want %+v", step, got, want)
		}
	}

	delivered := deliver(t, h, f, f.unit, job.DeliveryReviewRequest)
	check("the delivery", delivered.ID)

	apply(t, h, f, change(&delivered, job.EventCancel))
	check("the cancel", delivered.ID)

	failed := claimedWriteBack(t, h, f, f.unit, job.DeliveryReviewRequest)
	check("the claim", failed.ID)

	apply(t, h, f, change(&failed, job.EventPhaseFailed))
	check("the failed phase", failed.ID)

	given := claimedWriteBack(t, h, f, f.unit, job.DeliveryReviewRequest)
	given = apply(t, h, f, change(&given, job.EventRelease))
	check("the release", given.ID)

	apply(t, h, f, change(&given, job.EventExpire))
	check("the expiry", given.ID)

	testApprovedEditsNeverChange(t, h, f)
}

// testApprovedEditsNeverChange sends direct pushes that wait for an approval
// through the approval and the claim, and through a rejection. Nothing but the
// server shows the values of such a job before its commit.
func testApprovedEditsNeverChange(t *testing.T, h Harness, f fixture) {
	t.Helper()

	wait := func() (job.Job, job.Spec) {
		j := newWriteBack(f.unit, job.DeliveryDirectPush)
		j.Phases[0].Gates = []job.Gate{{
			Type: job.GateApproval, Name: "", Approvals: 1, Groups: nil, GroupIDs: nil, AllowSelf: false, Timeout: 0,
			BindPlan: false, Users: nil, UserIDs: nil,
			MachineIDs: nil, HumansOnly: false, UnitOwners: false, Scope: gate.Scope{},
			FreshAuth: gate.NoFreshAuth(),
		}}
		want := j.Spec
		stored := create(t, h, f, j, nil)

		return apply(t, h, f, change(&stored, job.EventNeedApproval)), want
	}

	decide := func(j *job.Job, v job.Verdict, ev job.Event) job.Job {
		c := change(j, ev)
		c.Approval = &job.Approval{
			Gate: job.GateApproval, For: []string{""}, Subject: "cy", Agent: "", Verdict: v, Comment: "ok", Plan: nil,
			At: time.Now().UTC().Add(-time.Second), Auth: "", AuthAt: time.Time{},
			Credential: identity.CredentialSession, MachineID: "",
		}

		if ev == job.EventRejected {
			c.Reason = "rejected by cy"
		}

		return apply(t, h, f, c)
	}

	check := func(step string, id job.ID, want *job.Spec) {
		if got := jobOf(t, h, id).Spec; !reflect.DeepEqual(got, *want) {
			t.Errorf("specification of a direct push after %s = %+v, want %+v", step, got, *want)
		}
	}

	j, want := wait()
	check("the wait for an approval", j.ID, &want)

	j = decide(&j, job.VerdictApprove, job.EventApproved)
	check("the approval", j.ID, &want)

	j = apply(t, h, f, dispatch(&j))
	claimOp(t, h, "instance-a", job.KindWriteBack, time.Minute)
	claimed(t, h, f, &j, "instance-a")
	check("the claim", j.ID, &want)

	refused, want := wait()
	decide(&refused, job.VerdictReject, job.EventRejected)
	check("the rejection", refused.ID, &want)
}
