package storetest

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func testEncryptedRelease(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, WorkspaceStore, namespace.Namespace) (workspace.Workspace, workspace.StateVersion)
	}{
		{"held lock", lockedWithState},
		{"unlocked", unlockedHoldState},
	} {
		t.Run("encrypted release/"+tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			ns := newWorkspaceNamespace(t, w.Workspaces, "acme")
			ws, current := tc.setup(t, w.Workspaces, ns)
			unfencedHold(t, w, ws, func(t *testing.T, s unfencedAdapter, in *holdCommit) {
				t.Helper()
				in.Parent = current.ID
				in.Release.Principal.TokenID = "trusted-token"
				in.Release.By.Subject, in.Release.By.TokenID = "forged", "forged"
				commit := func(c *holdCommit) error {
					return s.CommitEncryptedForTest(t.Context(), &c.Release, c.Before, c.Parent)
				}
				checkOverrideRefusals(t, w, in, commit)
				checkOverrideCommit(t, s, in, commit)
			})
		})
	}
}

func checkOverrideRefusals(t *testing.T, w ChangeHoldWorld, in *holdCommit, commit func(*holdCommit) error) {
	t.Helper()
	exec := func(stmt string) { w.Exec(t, stmt) }
	check := func(c *holdCommit, want error) {
		t.Helper()
		if err := commit(c); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	exec("UPDATE namespaces SET allow_forced_writes = TRUE")
	exec("UPDATE workspaces SET allow_forced_writes = TRUE")
	in.Before.Overrides.Forced = true
	check(in, workspace.ErrUploadDenied)
	exec("UPDATE state_versions SET client_encrypted = NULL")
	check(in, workspace.ErrStateBitUnknown)
	exec("UPDATE state_versions SET client_encrypted = TRUE")
	stale := *in
	stale.Parent = "sv-other"
	check(&stale, workspace.ErrConcurrentModification)
	stale = *in
	stale.Release.Fence.FailoverVersion++
	check(&stale, namespace.ErrFenced)
	stale = *in
	stale.Release.Principal.Subject = ""
	check(&stale, identity.ErrUnauthenticated)

	exec("UPDATE namespaces SET allow_forced_writes = FALSE")
	check(in, workspace.ErrClientEncrypted)
	exec("UPDATE namespaces SET allow_forced_writes = TRUE")
	exec("UPDATE workspaces SET allow_forced_writes = FALSE")
	in.Before.Overrides.Forced = false
	check(in, workspace.ErrClientEncrypted)
	exec("UPDATE workspaces SET allow_forced_writes = TRUE")
	in.Before.Overrides.Forced = true
}

func checkOverrideCommit(t *testing.T, s unfencedAdapter, in *holdCommit, commit func(*holdCommit) error) {
	t.Helper()
	disarm := s.ChangeAuditFaultForTest(t)
	err := commit(in)
	disarm()
	if err == nil || !strings.Contains(err.Error(), "injected fault") {
		t.Fatalf("change audit: %v", err)
	}
	assertReadsBack(t, s, in.Before)
	checkHoldCount(t, s, in, 1)
	ns := in.Before.Ref.Namespace
	if entries := listReleaseEntries(t, s, ns); len(entries) != 0 {
		t.Fatal("override entry survived rollback")
	}

	raceHoldCommit(t, in, commit)
	checkHoldCount(t, s, in, 0)
	entries := listReleaseEntries(t, s, ns)
	checkOverrideAudit(t, s, in, entries)
	checkOverrideWorkspace(t, s, in, entries[0])
}

func checkOverrideAudit(t *testing.T, s unfencedAdapter, in *holdCommit, entries []audit.Entry) {
	t.Helper()
	ns := in.Before.Ref.Namespace
	if len(entries) != 2 || entries[0].Kind != audit.KindChange || entries[1].Kind != audit.KindOverride ||
		len(entries[1].Changes) != 0 || len(entries[0].Changes) == 0 {
		t.Fatalf("expected change and override: %+v", entries)
	}
	checkOverrideActor(t, in, entries)
	checker, ok := s.(audit.Store)
	if !ok {
		t.Fatal("no audit checker")
	}
	chain, err := checker.Check(t.Context(), ns)
	if err != nil || !chain.Valid {
		t.Fatalf("audit chain: %+v, %v", chain, err)
	}
}

func checkOverrideActor(t *testing.T, in *holdCommit, entries []audit.Entry) {
	t.Helper()
	for i := range entries {
		e := &entries[i]
		if e.Version != "" || e.Subject != "admin" || e.TokenID != "trusted-token" || e.Reason != releaseReason ||
			e.ObjectID != in.Before.ID.String() ||
			e.Action != string(identity.ActionUnitWriteForced) ||
			!e.At.Equal(entries[0].At) {
			t.Fatalf("override identity: %+v", e)
		}
	}
}

func checkOverrideWorkspace(t *testing.T, s unfencedAdapter, in *holdCommit, entry audit.Entry) {
	t.Helper()
	want := in.Before
	if want.Lock.Locked() {
		want = forcedRelease(want, entry.At)
	}
	assertReadsBack(t, s, want)
	list, total, err := s.ListStateVersions(t.Context(), want.ID, workspace.Page{Limit: 2, Offset: 0})
	if err != nil || len(list) != 1 || total != 1 || list[0].ID != in.Parent || !list[0].ClientEncrypted.Encrypted() ||
		currentVersionID(t, s, want.ID) != in.Parent {
		t.Fatalf("encrypted version changed: %d, %v", total, err)
	}
}
