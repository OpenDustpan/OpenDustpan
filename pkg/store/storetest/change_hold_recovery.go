package storetest

import (
	"errors"
	"opendustpan.org/opendustpan/pkg/backup"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func testUnknownHoldRecovery(t *testing.T, src, dst ChangeHoldRestoreWorld) {
	t.Helper()
	id := seedRestoreUnit(t, src)
	s, ok := src.Workspaces.(unfencedAdapter)
	if !ok {
		t.Fatal("no unfenced test adapter")
	}
	before, err := s.GetWorkspaceByID(t.Context(), workspace.ID(id))
	if err != nil {
		t.Fatal(err)
	}
	ns, err := s.GetNamespace(t.Context(), before.Ref.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	src.Exec(t, restoreHoldRow(id, "job-1", "3, 'no-such-code', NULL, '', '', ''"))
	src.Exec(t, restoreHoldRow(id, "job-2", holdIsOpen))
	var in changehold.Release
	in.Unit = releaseTarget(t, before.Ref, before.ID, workspace.InventoryTool)
	in.Fence = ns.Fence()
	in.Principal.Kind, in.Principal.Subject = identity.KindPerson, "admin"
	in.By.Channel = audit.ChannelAPI
	in.Request = changehold.ReleaseRequest{Jobs: []string{"job-1", "job-2"}, Reason: releaseReason}
	commit := func() error { return s.CommitWithoutStateForTest(t.Context(), &in, before) }
	if err = commit(); !errors.Is(err, changehold.ErrChanged) {
		t.Fatalf("outside visible namespace: %v", err)
	}
	src.Exec(t, "UPDATE change_holds SET namespace_id = (SELECT id FROM namespaces WHERE name = 'acme')")
	if _, err = s.OpenUnitHolds(t.Context(), "acme", []string{id}); !errors.Is(err, changehold.ErrInvalid) {
		t.Fatalf("unrecognized reason in inventory: %v", err)
	}
	in.Request.Jobs = []string{"job-1"}
	if err = commit(); !errors.Is(err, changehold.ErrChanged) {
		t.Fatalf("partial request: %v", err)
	}
	in.Request.Jobs = append(in.Request.Jobs, "job-2")
	if err = commit(); err != nil {
		t.Fatal(err)
	}
	checkReleaseEntry(t, s, ns.Name, before, "")
	checkRecoveredBackup(t, src, dst, ns.ID.String())
}

func checkRecoveredBackup(t *testing.T, src, dst ChangeHoldRestoreWorld, owner string) {
	t.Helper()
	want := []StoredHold{
		{Job: "job-1", NamespaceID: owner, OpenCode: "no-such-code", EndKind: "released"},
		{Job: "job-2", NamespaceID: owner, OpenCode: "lease-ended", EndKind: "released"},
	}
	if got := src.Holds(t); !slices.Equal(got, want) {
		t.Fatalf("released: %+v", got)
	}
	files, sum, descs := PortableFiles(t, src.Store)
	_, stageErr := dst.Store.StagePortable(
		t.Context(),
		PortableOpener(files),
		backup.WantOf(sum),
		descs,
		StageAs(t, dst.Store),
	)
	if stageErr != nil {
		t.Fatal(stageErr)
	}
	if err := dst.Store.ApplyStaging(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := dst.Holds(t); !slices.Equal(got, want) {
		t.Fatalf("restored: %+v", got)
	}
}
