package workspace_test

import (
	"bytes"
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

func mergeUpload(t *testing.T, f fixture, job, content string, serial int64) (workspace.StateVersion, error) {
	t.Helper()

	cur, err := f.svc.Current(t.Context(), f.ws.ID)
	if err == nil {
		serial = cur.Serial + 1
	} else if !errors.Is(err, workspace.ErrNoState) {
		return workspace.StateVersion{}, err
	}
	pending, err := f.svc.BeginState(
		workspace.WithJob(t.Context(), job),
		f.ws.ID,
		"alice",
		newState("l1", serial, content),
		authority(forcedOnly(), nil),
	)
	if err != nil {
		return workspace.StateVersion{}, err
	}

	return f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(content))
}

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
	if _, err = mergeUpload(t, f, "job-a", upA, 2); err != nil {
		t.Fatalf("merge A: %v", err)
	}
	if _, err = mergeUpload(t, f, "job-b", upB, 2); err != nil {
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
		_, err := mergeUpload(t, f, "job-a", tc.content, 2)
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
	if _, err := mergeUpload(t, f, "job-a", upA, 2); err != nil {
		t.Fatalf("merge A: %v", err)
	}
	conflictB := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a-conflict"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b2"}}]}]}`
	_, err := mergeUpload(t, f, "job-b", conflictB, 2)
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
	// A job with no claim on the workspace takes the existing upload path:
	// the version is stored as sent, so its receipt equals its MD5.
	got, err := mergeUpload(t, f, "job-missing", up, 2)
	if err != nil {
		t.Fatalf("job with no claim: %v, want the plain upload path", err)
	}
	if got.Received.MD5 != got.MD5 {
		t.Fatalf("job with no claim: receipt %x differs from MD5 %x, want a plain upload", got.Received.MD5, got.MD5)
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
	_, err = mergeUpload(t, f, "job-a", strict, 2)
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
	pending, err := f.svc.BeginState(
		workspace.WithJob(ctx, "job-a"),
		f.ws.ID,
		"alice",
		newState("l1", 2, up),
		authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	first, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(up))
	if err != nil {
		t.Fatalf("first merge: %v", err)
	}
	second, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(up))
	if err != nil {
		t.Fatalf("retry merge: %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("retry created different version %s vs %s", first.ID, second.ID)
	}
}

// mergeBase is the base state of the receipt tests: one resource instance.
const mergeBase = `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}]}`

// mergeRequest is the request of job-a. Its trailing newline makes the request
// bytes differ from the merged bytes that the server stores.
const mergeRequest = `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]}]}` + "\n"

// mergedUpload declares and merges the request of job-a on a fixture with a
// claim. It returns the declaration and the finalized merged version.
func mergedUpload(t *testing.T, f fixture) (workspace.PendingState, workspace.StateVersion) {
	t.Helper()

	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if err := f.push(t, newState("l1", 1, mergeBase), mergeBase); err != nil {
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

	pending, err := f.svc.BeginState(
		workspace.WithJob(ctx, "job-a"), f.ws.ID, "alice",
		newState("l1", 2, mergeRequest), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	merged, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if err != nil {
		t.Fatalf("merge: %v", err)
	}

	return pending, merged
}

// TestMergeRetry_ComparesUploadReceipt proves a retry of a finalized upload is
// compared with the receipt of the upload, never with the MD5 and size of the
// stored content. Case (c) is the removal test of the zero-receipt guard.
func TestMergeRetry_ComparesUploadReceipt(t *testing.T) {
	t.Parallel()

	t.Run("a: the original request bytes return the published version", func(t *testing.T) {
		t.Parallel()

		f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
		pending, merged := mergedUpload(t, f)

		if merged.Received.Size != int64(len(mergeRequest)) || merged.Received.MD5 != rawSum(mergeRequest) {
			t.Fatalf("receipt = %v, want the MD5 and size of the request", merged.Received)
		}

		again, err := f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
		if err != nil {
			t.Fatalf("retry: %v", err)
		}
		if again.ID != merged.ID || again.Serial != merged.Serial {
			t.Fatalf("retry = %s serial %d, want %s serial %d", again.ID, again.Serial, merged.ID, merged.Serial)
		}

		cur, err := f.svc.Current(t.Context(), f.ws.ID)
		if err != nil || cur.ID != merged.ID || cur.Serial != 2 {
			t.Fatalf("current = %s serial %d, %v; want %s serial 2 (no second merge)", cur.ID, cur.Serial, err, merged.ID)
		}
	})

	t.Run("b: other bytes are denied", func(t *testing.T) {
		t.Parallel()

		f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
		pending, _ := mergedUpload(t, f)

		_, err := f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest+" "))
		if !errors.Is(err, workspace.ErrUploadDenied) {
			t.Fatalf("retry with other bytes: %v, want ErrUploadDenied", err)
		}
	})

	t.Run("c: a version with a zero receipt denies even bytes that match its MD5 and size", func(t *testing.T) {
		t.Parallel()

		f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
		ctx := t.Context()
		if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
			t.Fatalf("lock: %v", err)
		}
		pending, err := f.svc.BeginState(ctx, f.ws.ID, "alice", newState("l1", 1, mergeBase), authority(forcedOnly(), noRecord))
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		done, err := f.svc.Upload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeBase))
		if err != nil {
			t.Fatalf("upload: %v", err)
		}

		// A restored version has no receipt: clear the one the upload kept.
		f.store.mu.Lock()
		stored := f.store.versions[done.ID]
		stored.Received = workspace.UploadReceipt{}
		f.store.versions[done.ID] = stored
		f.store.mu.Unlock()

		_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeBase))
		if !errors.Is(err, workspace.ErrUploadDenied) {
			t.Fatalf("retry of a zero receipt: %v, want ErrUploadDenied", err)
		}
	})

	t.Run("d: a changed stored blob fails Open with ErrStoredContentMismatch", func(t *testing.T) {
		t.Parallel()

		blobs, _ := openDirBlobs(t)
		f := newFixtureSized(t, blobs, blobguardtest.None{}, nil, 1<<20)
		_, merged := mergedUpload(t, f)

		sealed, err := f.secrets.SealState(
			t.Context(), f.ws.Ref.Namespace, f.ws.ID.String(), string(merged.ID), strings.NewReader("tampered"),
		)
		if err != nil {
			t.Fatalf("seal: %v", err)
		}
		tampered, err := io.ReadAll(sealed)
		if err != nil {
			t.Fatalf("read sealed: %v", err)
		}
		if err = blobs.Delete(t.Context(), merged.Content); err != nil {
			t.Fatalf("delete blob: %v", err)
		}
		if err = blobs.Put(t.Context(), merged.Content, bytes.NewReader(tampered)); err != nil {
			t.Fatalf("tamper blob: %v", err)
		}

		rc, err := f.svc.Open(t.Context(), merged)
		if err == nil {
			_, err = io.Copy(io.Discard, rc)
			err = errors.Join(err, rc.Close())
		}
		if !errors.Is(err, workspace.ErrStoredContentMismatch) {
			t.Fatalf("open of a changed blob: %v, want ErrStoredContentMismatch", err)
		}
	})
}

// claimedFixture locks the workspace, pushes the base state, registers a claim
// for job-a on the instance null_resource.a and locks again. It returns the
// base version.
func claimedFixture(t *testing.T, f fixture) workspace.StateVersion {
	t.Helper()

	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if err := f.push(t, newState("l1", 1, mergeBase), mergeBase); err != nil {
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

	return base
}

// TestMergeStateUpload_FindsClaimByJob proves the service finds the claim of a
// stored version by the job of its origin and the workspace of the version.
func TestMergeStateUpload_FindsClaimByJob(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// job is the job whose token declares the version; empty is no job.
		job string
		// end ends the claim of job-a before the upload.
		end bool
		// wantErr is the error of the upload; nil means that it succeeds.
		wantErr error
		// merged reports that the version took the merge path: the stored
		// bytes differ from the request bytes, so MD5 differs from the receipt.
		merged bool
	}{
		{name: "an accepted claim takes the merge path", job: "job-a", end: false, wantErr: nil, merged: true},
		{name: "an ended claim is ErrClaimEnded", job: "job-a", end: true, wantErr: workspace.ErrClaimEnded, merged: false},
		{name: "a job with no claim takes the upload path", job: "job-b", end: false, wantErr: nil, merged: false},
		{name: "a version with no job takes the upload path", job: "", end: false, wantErr: nil, merged: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
			claimedFixture(t, f)
			ctx := t.Context()

			if tc.end {
				reg, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
					Workspaces: f.store, Versions: f.store, Deleted: f.store, Manual: nil,
					Store: f.claims, Now: func() time.Time { return *f.now }, Lease: 0,
				})
				if err != nil {
					t.Fatalf("registry: %v", err)
				}
				fence := namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}
				if _, err = reg.ReleaseByJob(ctx, fence, "job-a", *f.now); err != nil {
					t.Fatalf("end claim: %v", err)
				}
			}

			declCtx := ctx
			if tc.job != "" {
				declCtx = workspace.WithJob(ctx, tc.job)
			}
			pending, err := f.svc.BeginState(
				declCtx, f.ws.ID, "alice", newState("l1", 2, mergeRequest), authority(forcedOnly(), nil),
			)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}

			got, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || errors.Is(err, workspace.ErrClaimRequired) {
					t.Fatalf("upload: %v, want %v and not ErrClaimRequired", err, tc.wantErr)
				}

				return
			}
			if err != nil {
				t.Fatalf("upload: %v", err)
			}

			if differs := got.MD5 != got.Received.MD5; differs != tc.merged {
				t.Fatalf("merged = %v, want %v (MD5 %x, receipt %x)", differs, tc.merged, got.MD5, got.Received.MD5)
			}
		})
	}
}

// TestMergeStateUpload proves a merge publishes the merged state as the next
// serial, keeps the receipt of the request, and answers a retry with the same
// capability and bytes with the published version.
func TestMergeStateUpload(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := claimedFixture(t, f)
	ctx := t.Context()

	pending, err := f.svc.BeginState(
		workspace.WithJob(ctx, "job-a"), f.ws.ID, "alice",
		newState("l1", 2, mergeRequest), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	first, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if first.Serial != base.Serial+1 || first.Status != workspace.StatusFinalized {
		t.Fatalf("version = serial %d status %s, want serial %d finalized", first.Serial, first.Status, base.Serial+1)
	}

	retry, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if err != nil || retry.ID != first.ID || retry.Serial != first.Serial {
		t.Fatalf("retry = %s serial %d, %v; want %s serial %d", retry.ID, retry.Serial, err, first.ID, first.Serial)
	}
}
