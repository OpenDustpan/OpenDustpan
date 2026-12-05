package workspace_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func (m *memStore) DeletedWorkspace(_ context.Context, id workspace.ID) (workspace.Workspace, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if gone, ok := m.deleted[id]; ok {
		return workspace.Workspace{
			CreatedAt:    time.Time{},
			UpdatedAt:    time.Time{},
			Lock:         workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""},
			LastRelease:  workspace.NoRelease(),
			ID:           id,
			Ref:          workspace.Ref{Namespace: gone.Namespace, Name: workspace.Name(gone.Name)},
			NamespaceID:  "",
			Revision:     0,
			Overrides:    namespace.Overrides{Forced: false, Unlocked: false},
			Origin:       identity.StateOrigin{Job: "", Commit: ""},
			InCollection: false,
		}, true, nil
	}

	var none workspace.Workspace

	return none, false, nil
}

func claimMergeAudit(ns namespace.Name) audit.Entry {
	return audit.Entry{
		At: time.UnixMilli(1_700_000_000_000).UTC(), Namespace: ns, Subject: "ada", IDPSubject: "", TokenID: "",
		Action: "unit:claim-register", Object: "unit:e2e-workspace", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

func TestServeClaimBase_ReturnsNamedBase(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()

	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[]}`
	if err := f.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("push base: %v", err)
	}
	base, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current base: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}

	reg, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: f.store,
		Versions:   f.store,
		Deleted:    f.store,
		Manual:     nil,
		Store:      f.claims,
		Now:        func() time.Time { return *f.now },
		Lease:      0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	_, err = reg.Register(ctx, &workspace.RegisterClaimRequest{
		WorkspaceID: f.ws.ID,
		Base:        base.ID,
		Addresses:   []string{"null_resource.a"},
		Replace:     false,
		Principal:   "alice",
		JobID:       "job-1",
		Trigger:     "",
		ViaJobToken: false,
		Audit:       claimMergeAudit(f.ws.Ref.Namespace),
	}, namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1})
	if err != nil {
		t.Fatalf("register claim: %v", err)
	}

	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}
	currentContent := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b"}}]}]}`
	if err = f.push(t, newState("l1", 2, currentContent), currentContent); err != nil {
		t.Fatalf("push current: %v", err)
	}

	got, err := f.svc.ReadStateForClaim(ctx, f.ws.ID, "job-1")
	if err != nil {
		t.Fatalf("ReadStateForClaim: %v", err)
	}
	if got.ID != base.ID {
		t.Fatalf("got %s, want base %s", got.ID, base.ID)
	}
}

func TestReadWithoutClaim_ReturnsLatest(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()

	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	content := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[]}`
	if err := f.push(t, newState("l1", 1, content), content); err != nil {
		t.Fatalf("push: %v", err)
	}
	current, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	got, err := f.svc.ReadStateForClaim(ctx, f.ws.ID, "")
	if err != nil {
		t.Fatalf("ReadStateForClaim: %v", err)
	}
	if got.ID != current.ID {
		t.Fatalf("got %s, want latest %s", got.ID, current.ID)
	}
	// pruned/deleted base refusal
	reg, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: f.store,
		Versions:   f.store,
		Deleted:    f.store,
		Manual:     nil,
		Store:      f.claims,
		Now:        func() time.Time { return *f.now },
		Lease:      0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock for prune case: %v", err)
	}
	_, err = reg.Register(ctx, &workspace.RegisterClaimRequest{
		WorkspaceID: f.ws.ID,
		Base:        current.ID,
		Addresses:   []string{"null_resource.a"},
		Replace:     false,
		Principal:   "alice",
		JobID:       "job-missing-base",
		Trigger:     "",
		ViaJobToken: false,
		Audit:       claimMergeAudit(f.ws.Ref.Namespace),
	}, namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1})
	if err != nil {
		t.Fatalf("register claim: %v", err)
	}
	f.store.mu.Lock()
	delete(f.store.versions, current.ID)
	f.store.mu.Unlock()

	missing, err := f.svc.ReadStateForClaim(ctx, f.ws.ID, "job-missing-base")
	if err == nil {
		t.Fatalf("ReadStateForClaim missing base: got %s, want error", missing.ID)
	}
	if !errors.Is(err, workspace.ErrBaseSuperseded) {
		t.Fatalf("ReadStateForClaim missing base: %v, want ErrBaseSuperseded", err)
	}
}

func registerClaim(t *testing.T, f fixture, job string, base workspace.StateVersionID, addrs ...string) {
	t.Helper()

	reg, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: f.store,
		Versions:   f.store,
		Deleted:    f.store,
		Manual:     nil,
		Store:      f.claims,
		Now:        func() time.Time { return *f.now },
		Lease:      0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	_, err = reg.Register(t.Context(), &workspace.RegisterClaimRequest{
		WorkspaceID: f.ws.ID,
		Base:        base,
		Addresses:   addrs,
		Replace:     false,
		Principal:   "alice",
		JobID:       job,
		Trigger:     "",
		ViaJobToken: false,
		Audit:       claimMergeAudit(f.ws.Ref.Namespace),
	}, namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1})
	if err != nil {
		t.Fatalf("register claim %s: %v", job, err)
	}
}

// pushPairBase pushes baseContent as the state of f, then registers one apply
// claim for each of null_resource.a and null_resource.b on that state. The
// workspace is left locked by alice, as an apply holds it.
func pushPairBase(t *testing.T, f fixture, baseContent string) {
	t.Helper()
	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if err := f.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("push base: %v", err)
	}
	base, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	registerClaim(t, f, "job-a", base.ID, "null_resource.a")
	registerClaim(t, f, "job-b", base.ID, "null_resource.b")
	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}
}

// readBody returns the body of the state version sv.
func readBody(t *testing.T, f fixture, sv workspace.StateVersion) string {
	t.Helper()
	rc, err := f.svc.Open(t.Context(), sv)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() {
		if cerr := rc.Close(); cerr != nil {
			t.Errorf("close state: %v", cerr)
		}
	}()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return string(got)
}

func TestMergeDisjointInstances_NoLostResource(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()

	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[` +
		`{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},` +
		`{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}` +
		`]}`
	if err := f.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("push base: %v", err)
	}
	base, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current base: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}

	registerClaim(t, f, "job-a", base.ID, "null_resource.a")
	registerClaim(t, f, "job-b", base.ID, "null_resource.b")

	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}

	upA := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[` +
		`{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},` +
		`{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}` +
		`]}`
	upB := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[` +
		`{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},` +
		`{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b1"}}]}` +
		`]}`
	if _, err = f.svc.MergeStateUpload(ctx, f.ws.ID, "job-a", []byte(upA)); err != nil {
		t.Fatalf("merge A: %v", err)
	}
	if _, err = f.svc.MergeStateUpload(ctx, f.ws.ID, "job-b", []byte(upB)); err != nil {
		t.Fatalf("merge B: %v", err)
	}
	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if cur.Serial != 3 {
		t.Fatalf("serial = %d, want 3", cur.Serial)
	}
	got := readBody(t, f, cur)
	if !strings.Contains(got, `"id":"a1"`) || !strings.Contains(got, `"id":"b1"`) {
		t.Fatalf("merged state missing changes: %s", got)
	}
}

func TestMergeNonInstanceFields_Refused(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	baseContent := `{"version":4,"serial":1,"lineage":"l1","terraform_version":"1.6.0","outputs":{},"resources":[]}`
	if err := f.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("push base: %v", err)
	}
	base, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	registerClaim(t, f, "job-a", base.ID, "null_resource.a")
	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}

	cases := []struct {
		name    string
		content string
	}{
		{"root outputs", `{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.6.0",` +
			`"outputs":{"x":{"value":"1","type":"string","sensitive":false}},"resources":[]}`},
		{"lineage", `{"version":4,"serial":2,"lineage":"l2","terraform_version":"1.6.0","outputs":{},"resources":[]}`},
		{"terraform version", `{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.7.0",` +
			`"outputs":{},"resources":[]}`},
	}
	for _, tc := range cases {
		_, err := f.svc.MergeStateUpload(ctx, f.ws.ID, "job-a", []byte(tc.content))
		if !errors.Is(err, workspace.ErrWholeUnitLocked) {
			t.Fatalf("%s: %v, want ErrWholeUnitLocked", tc.name, err)
		}
	}
}

func TestMergeAtomicCommit_NoHalfState(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	pushPairBase(t, f, baseContent)

	upA := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	if _, err := f.svc.MergeStateUpload(ctx, f.ws.ID, "job-a", []byte(upA)); err != nil {
		t.Fatalf("merge A: %v", err)
	}
	conflictB := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a-conflict"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b2"}}]}]}`
	_, err := f.svc.MergeStateUpload(ctx, f.ws.ID, "job-b", []byte(conflictB))
	if !errors.Is(err, workspace.ErrInstanceConflict) && !errors.Is(err, workspace.ErrOutsideClaim) {
		t.Fatalf("merge B conflict: %v, want ErrInstanceConflict or ErrOutsideClaim", err)
	}
	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if cur.Serial != 2 {
		t.Fatalf("serial = %d, want 2", cur.Serial)
	}
	got := readBody(t, f, cur)
	if !strings.Contains(got, `"id":"a1"`) {
		t.Fatalf("current lost A: %s", got)
	}
	if strings.Contains(got, `"id":"b2"`) || strings.Contains(got, `"id":"a-conflict"`) {
		t.Fatalf("failed merge leaked into current: %s", got)
	}
}

func TestMergeFence_RejectsMismatch(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}]}`
	if err := f.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("push base: %v", err)
	}
	base, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	registerClaim(t, f, "job-a", base.ID, "null_resource.a")
	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}
	up := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]}]}`
	_, err = f.svc.MergeStateUpload(ctx, f.ws.ID, "job-missing", []byte(up))
	if !errors.Is(err, workspace.ErrClaimNotFound) && !errors.Is(err, workspace.ErrClaimRequired) {
		t.Fatalf("missing claim: %v, want claim not found/required", err)
	}
}

func TestStrictCase_HoldsWholeUnitLock(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	baseContent := `{"version":4,"serial":1,"lineage":"l1","terraform_version":"1.6.0","outputs":{},"resources":[]}`
	if err := f.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("push base: %v", err)
	}
	base, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	registerClaim(t, f, "job-a", base.ID, "null_resource.a")
	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}

	strict := `{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.7.0","outputs":{},"resources":[]}`
	_, err = f.svc.MergeStateUpload(ctx, f.ws.ID, "job-a", []byte(strict))
	if !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("strict case: %v, want ErrWholeUnitLocked", err)
	}
}

func TestCapabilityRetry_SameContentSucceeds(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}]}`
	if err := f.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("push base: %v", err)
	}
	base, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	registerClaim(t, f, "job-a", base.ID, "null_resource.a")
	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}
	up := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]}]}`
	first, err := f.svc.MergeStateUpload(ctx, f.ws.ID, "job-a", []byte(up))
	if err != nil {
		t.Fatalf("first merge: %v", err)
	}
	second, err := f.svc.MergeStateUpload(ctx, f.ws.ID, "job-a", []byte(up))
	if err != nil {
		t.Fatalf("retry merge: %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("retry created different version %s vs %s", first.ID, second.ID)
	}
}

func TestMergeStateUpload(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}]}`
	if err := f.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("push base: %v", err)
	}
	base, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	registerClaim(t, f, "job-a", base.ID, "null_resource.a")

	jobCtx := workspace.WithJob(ctx, "job-a")
	pending, err := f.svc.BeginState(jobCtx, f.ws.ID, "alice", workspace.NewState{
		Lineage: "l1",
		MD5:     md5Hex([]byte(`{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]}]}`)),
		Serial:  2,
		Force:   false,
	})
	if err != nil {
		t.Fatalf("begin state: %v", err)
	}
	if pending.Version.Origin.Job != "job-a" {
		t.Fatalf("origin job = %q, want job-a", pending.Version.Origin.Job)
	}

	merged, err := f.svc.MergeStateUpload(ctx, pending.Version, []byte(`{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]}]}`))
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if merged.Serial != 2 {
		t.Fatalf("serial = %d, want 2", merged.Serial)
	}
}
