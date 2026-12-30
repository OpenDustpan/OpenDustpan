package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// holdCommit captures the values read before staging the fence.
type holdCommit struct {
	Release changehold.Release
	Before  workspace.Workspace
	Parent  workspace.StateVersionID
	Version workspace.StateVersion
}

// holdCommitStore provides the state, audit and open hold reads after commit.
type holdCommitStore interface {
	WorkspaceStore
	changehold.UnitReader
}

// checkHoldCommit exercises only the private transaction with existing plaintext state.
func checkHoldCommit(t *testing.T, world ChangeHoldWorld) {
	t.Helper()
	type adapter interface {
		holdCommitStore
		HoldCommitFaultForTest(t *testing.T, on bool)
		CommitHoldForTest(
			ctx context.Context,
			in *changehold.Release,
			before workspace.Workspace,
			expected workspace.StateVersionID,
			sv workspace.StateVersion,
		) error
	}
	s, ok := world.Workspaces.(adapter)
	if !ok {
		t.Fatalf("no hold release test adapter on %T", world.Workspaces)
	}
	exec := func(stmt string) { world.Exec(t, stmt) }
	commit := func(c *holdCommit) error {
		return s.CommitHoldForTest(t.Context(), &c.Release, c.Before, c.Parent, c.Version)
	}
	ns := newWorkspaceNamespace(t, s, "acme")
	locked, current := lockedWithState(t, s, ns)
	unlockTestWorkspace(t, s, ns, locked.Ref)
	w, err := s.GetWorkspace(t.Context(), locked.Ref)
	if err != nil {
		t.Fatal(err)
	}
	exec(OpenHoldStatement(w.ID.String()))
	const otherJob = "job-second-held"
	exec(openHoldOfJob(w.ID.String(), otherJob))
	sv := newFenceVersion(t, w, 2, now().Add(2*time.Hour))
	stageFence(t, s, ns, sv)

	var in holdCommit
	in.Before, in.Parent, in.Version = w, current.ID, sv
	in.Release.Unit = releaseTarget(t, w.Ref, w.ID, workspace.InventoryTool)
	in.Release.Fence = ns.Fence()
	in.Release.Principal.Kind, in.Release.Principal.Subject = identity.KindPerson, sv.FenceBy
	in.Release.By.Channel = audit.ChannelAPI
	in.Release.Request = changehold.ReleaseRequest{Jobs: []string{lostJob, otherJob}, Reason: releaseReason}

	exec("UPDATE change_holds SET tool = 'opentofu'")
	if outside := commit(&in); !errors.Is(outside, changehold.ErrChanged) {
		t.Fatalf("opening outside current namespace: %v", outside)
	}
	exec("UPDATE change_holds SET namespace_id = (SELECT id FROM namespaces WHERE name = 'acme')")
	checkHoldCommitRefusals(t, &in, exec, commit)
	s.HoldCommitFaultForTest(t, true)
	err = commit(&in)
	s.HoldCommitFaultForTest(t, false)
	if err == nil || !strings.Contains(err.Error(), "injected fault") {
		t.Fatalf("audit append: %v", err)
	}
	checkHoldCommitRollback(t, s, &in)
	raceHoldCommit(t, &in, commit)
	assertFenceCurrent(t, s, sv)
	assertFenceHistory(t, s, w.ID, sv, current)
	checkReleaseEntry(t, s, ns.Name, w, "2")
	checkHoldCount(t, s, &in, 0)
}

func checkHoldCommitRefusals(t *testing.T, in *holdCommit, exec func(string), commit func(*holdCommit) error) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		alter func(*holdCommit)
		want  error
	}{
		{"revision", func(c *holdCommit) { c.Before.Revision-- }, workspace.ErrConcurrentModification},
		{"parent", func(c *holdCommit) { c.Parent = c.Version.ID }, workspace.ErrConcurrentModification},
		{"namespace fence", func(c *holdCommit) { c.Release.Fence.FailoverVersion++ }, namespace.ErrFenced},
		{"actor", func(c *holdCommit) { c.Release.Principal.Subject = "user:other" }, workspace.ErrUploadDenied},
		{"staged actor", func(c *holdCommit) {
			c.Release.Principal.Subject = "user:other"
			c.Version.FenceBy = c.Release.Principal.Subject
		}, workspace.ErrUploadDenied},
		{"staged content", func(c *holdCommit) { c.Version.MD5[0]++ }, workspace.ErrUploadDenied},
		{"encrypted fence", func(c *holdCommit) { c.Version.ClientEncrypted = workspace.ClientEncryptedYes }, workspace.ErrUploadDenied},
	} {
		c := *in
		tc.alter(&c)
		if err := commit(&c); !errors.Is(err, tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
	exec("UPDATE state_versions SET client_encrypted = TRUE WHERE status = 'finalized'")
	if err := commit(in); !errors.Is(err, workspace.ErrClientEncrypted) {
		t.Fatalf("encrypted current state: %v", err)
	}
	exec("UPDATE state_versions SET client_encrypted = NULL WHERE status = 'finalized'")
	if err := commit(in); !errors.Is(err, workspace.ErrStateBitUnknown) {
		t.Fatalf("unknown encryption: %v", err)
	}
	exec("UPDATE state_versions SET client_encrypted = FALSE WHERE status = 'finalized'")
}

func checkHoldCommitRollback(t *testing.T, s holdCommitStore, in *holdCommit) {
	t.Helper()
	if got := currentVersionID(t, s, in.Version.Workspace); got != in.Parent {
		t.Fatalf("current version after rollback: %s", got)
	}
	v, err := s.GetStateVersion(t.Context(), in.Version.ID)
	if err != nil || v.Status != workspace.StatusPending {
		t.Fatalf("staged fence after rollback: %s, %v", v.Status, err)
	}
	if len(listReleaseEntries(t, s, in.Release.Fence.Namespace)) != 0 {
		t.Fatal("rolled back release has an audit entry")
	}
	checkHoldCount(t, s, in, 2)
}

func checkHoldCount(t *testing.T, s holdCommitStore, in *holdCommit, want int) {
	t.Helper()
	ids := []string{in.Version.Workspace.String()}
	rows, err := s.OpenUnitHolds(t.Context(), in.Release.Fence.Namespace.String(), ids)
	if err != nil || len(rows) != want {
		t.Fatalf("got %d open holds, want %d: %v", len(rows), want, err)
	}
}

func raceHoldCommit(t *testing.T, in *holdCommit, commit func(*holdCommit) error) {
	t.Helper()
	start := make(chan struct{})
	done := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			done <- commit(in)
		}()
	}
	close(start)
	a, b := <-done, <-done
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, changehold.ErrNone) {
		t.Fatalf("concurrent releases: %v and %v", a, b)
	}
}
