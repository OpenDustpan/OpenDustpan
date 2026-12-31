package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func checkLockedCommitRefusals(t *testing.T, in *holdCommit, exec func(string), commit func(*holdCommit) error) {
	t.Helper()

	// The same holder now has a different job. The pre-stage lock and its
	// revision cannot grant permission to remove this acquisition.
	exec("UPDATE workspaces SET lock_job_id = 'job-new-writer'")
	if err := commit(in); !errors.Is(err, changehold.ErrInUse) {
		t.Fatalf("competing job: %v", err)
	}
	exec("UPDATE workspaces SET lock_job_id = 'job-ops'")

	stale := *in
	stale.Before.Lock.ID = "lock-older"
	if err := commit(&stale); !errors.Is(err, workspace.ErrConcurrentModification) {
		t.Fatalf("stale acquisition: %v", err)
	}

	for name, alter := range map[string]func(*holdCommit){
		"record actor": func(c *holdCommit) { c.After.LastRelease.By = "other-person" },
		"record time":  func(c *holdCommit) { c.After.LastRelease.At = c.Before.Lock.LockedAt },
		"staged time": func(c *holdCommit) {
			c.Version.CreatedAt = c.Version.CreatedAt.Add(time.Second)
			c.Version.FinalizedAt = c.Version.CreatedAt
			c.After = forcedRelease(c.Before, c.Version.FinalizedAt)
		},
		"workspace settings": func(c *holdCommit) { c.After.Overrides.Forced = true },
		"kept lock":          func(c *holdCommit) { c.After.Lock = c.Before.Lock },
	} {
		c := *in
		alter(&c)
		if err := commit(&c); !errors.Is(err, workspace.ErrUploadDenied) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func checkForcedHoldRelease(t *testing.T, s holdCommitStore, in *holdCommit) {
	t.Helper()
	assertReadsBack(t, s, in.After)
	r := in.After.LastRelease
	stored := inventoryLastRelease(t, s, in.Before.Ref.Namespace, in.Before.Ref.Name.String())
	if stored == nil || stored.LockID != r.LockID || stored.Holder != r.Holder || stored.By != r.By ||
		stored.Kind != string(r.Kind) || !stored.At.Equal(r.At) {
		t.Fatalf("inventory has the wrong last release: %+v", stored)
	}

	checkReleaseRepeat(t, s, in)
	checkForcedAudit(t, s, &in.Before)
}

func checkReleaseRepeat(t *testing.T, s holdCommitStore, in *holdCommit) {
	t.Helper()
	r := in.After.LastRelease
	repeat := workspace.ReleaseRepeat{LockID: r.LockID, Holder: r.Holder, Caller: r.By, Kind: workspace.ReleaseForced}
	got, err := s.GetWorkspaceByID(t.Context(), in.Before.ID)
	if err != nil || !got.RepeatsRelease(r.At.Add(time.Second), repeat) {
		t.Fatalf("lost forced-release repeat: %v", err)
	}
	repeat.Caller = "other-person"
	if got.RepeatsRelease(r.At.Add(time.Second), repeat) {
		t.Fatal("a different person repeated the release")
	}
}

func checkForcedAudit(t *testing.T, s holdCommitStore, before *workspace.Workspace) {
	t.Helper()
	entries := listReleaseEntries(t, s, before.Ref.Namespace)
	const withClaim = 2
	if len(entries) != withClaim {
		t.Fatalf("got %d entries for the claim and one release", len(entries))
	}
	for i := range entries {
		e := &entries[i]
		if e.Action == string(identity.ActionUnitWriteForced) {
			checkLockChanges(t, before, e)
			return
		}
	}
	t.Fatal("missing forced release entry")
}

func checkLockChanges(t *testing.T, before *workspace.Workspace, e *audit.Entry) {
	t.Helper()
	if e.ObjectID != before.ID.String() || e.Version != "2" || e.Reason != releaseReason {
		t.Fatal("release audit entry omits the fence or reason")
	}
	old := make(map[string]string)
	for i := range e.Changes {
		change := &e.Changes[i]
		if change.Old != nil {
			old[change.Key] = *change.Old
		}
	}
	if old["lock-holder"] != before.Lock.Holder || old["locked-at"] != before.Lock.LockedAt.UTC().Format(time.RFC3339) {
		t.Fatal("release audit entry omits the lock it ended")
	}
}
