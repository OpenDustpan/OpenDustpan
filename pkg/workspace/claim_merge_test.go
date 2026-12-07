package workspace_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type mergeInput struct {
	job     string
	content string
	serial  int64
}

func mergeUpload(ctx context.Context, t *testing.T, f fixture, in mergeInput) (workspace.StateVersion, error) {
	t.Helper()

	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err == nil {
		in.serial = cur.Serial + 1
	} else if !errors.Is(err, workspace.ErrNoState) {
		return workspace.StateVersion{}, err
	}
	pending, err := f.svc.BeginState(
		workspace.WithJob(ctx, in.job),
		f.ws.ID,
		"alice",
		newState("l1", in.serial, in.content),
		authority(forcedOnly(), nil),
	)
	if err != nil {
		return workspace.StateVersion{}, err
	}

	return f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(in.content))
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
	if _, err = mergeUpload(ctx, t, f, mergeInput{job: "job-a", content: upA, serial: 2}); err != nil {
		t.Fatalf("merge A: %v", err)
	}
	if _, err = mergeUpload(ctx, t, f, mergeInput{job: "job-b", content: upB, serial: 2}); err != nil {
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

func checkWholeUnitCase(t *testing.T, f fixture, content string) {
	t.Helper()

	ctx := t.Context()
	_, err := mergeUpload(ctx, t, f, mergeInput{job: "job-a", content: content, serial: 2})
	if !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("content %s: %v, want ErrWholeUnitLocked", content, err)
	}
}

func checkReplacementRefused(t *testing.T) {
	t.Helper()

	ctx := t.Context()
	rf := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	baseWithA := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}]}`
	pushPairBase(t, rf, baseWithA)
	upA := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]}]}`
	if _, err := mergeUpload(ctx, t, rf, mergeInput{job: "job-a", content: upA, serial: 2}); err != nil {
		t.Fatalf("replacement setup merge A: %v", err)
	}
	replacement := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a-replaced"},"deposed_key":"x"}]}]}`
	_, err := mergeUpload(ctx, t, rf, mergeInput{job: "job-b", content: replacement, serial: 3})
	if !errors.Is(err, workspace.ErrInstanceConflict) && !errors.Is(err, workspace.ErrOutsideClaim) {
		t.Fatalf("replacement: %v, want ErrInstanceConflict or ErrOutsideClaim", err)
	}
}

func checkDeleteRefused(t *testing.T) {
	t.Helper()

	ctx := t.Context()
	df := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	baseWithAB := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	pushPairBase(t, df, baseWithAB)
	upA2 := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	if _, err := mergeUpload(ctx, t, df, mergeInput{job: "job-a", content: upA2, serial: 2}); err != nil {
		t.Fatalf("delete setup merge A: %v", err)
	}
	deleted := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	_, err := mergeUpload(ctx, t, df, mergeInput{job: "job-b", content: deleted, serial: 2})
	if !errors.Is(err, workspace.ErrInstanceConflict) && !errors.Is(err, workspace.ErrOutsideClaim) {
		t.Fatalf("delete: %v, want ErrInstanceConflict or ErrOutsideClaim", err)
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

	checkWholeUnitCase(
		t,
		f,
		`{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.6.0","outputs":{"x":{"value":"1","type":"string","sensitive":false}},"resources":[]}`,
	)
	checkWholeUnitCase(
		t,
		f,
		`{"version":4,"serial":2,"lineage":"l2","terraform_version":"1.6.0","outputs":{},"resources":[]}`,
	)
	checkWholeUnitCase(
		t,
		f,
		`{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.7.0","outputs":{},"resources":[]}`,
	)
	checkWholeUnitCase(
		t,
		f,
		`{"version":5,"serial":2,"lineage":"l1","terraform_version":"1.6.0","outputs":{},"resources":[]}`,
	)
	checkReplacementRefused(t)
	checkDeleteRefused(t)
}

type mergeResult struct {
	sv  workspace.StateVersion
	err error
}

func checkConcurrentWinner(t *testing.T, baseContent string) {
	t.Helper()

	cf := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	pushPairBase(t, cf, baseContent)
	cctx := t.Context()
	upA2 := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	upB2 := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b1"}}]}]}`
	pendingA, err := cf.svc.BeginState(
		workspace.WithJob(cctx, "job-a"), cf.ws.ID, "alice", newState("l1", 2, upA2), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("concurrent begin A: %v", err)
	}
	pendingB, beginErr := cf.svc.BeginState(
		workspace.WithJob(cctx, "job-b"), cf.ws.ID, "alice", newState("l1", 2, upB2), authority(forcedOnly(), nil),
	)
	if beginErr != nil {
		t.Fatalf("concurrent begin B: %v", beginErr)
	}
	results := make([]mergeResult, 2)
	var wg sync.WaitGroup
	wg.Go(func() {
		sv, mergeErr := cf.svc.MergeStateUpload(cctx, pendingA.Version.ID, pendingA.Upload, strings.NewReader(upA2))
		results[0] = mergeResult{sv: sv, err: mergeErr}
	})
	wg.Go(func() {
		sv, mergeErr := cf.svc.MergeStateUpload(cctx, pendingB.Version.ID, pendingB.Upload, strings.NewReader(upB2))
		results[1] = mergeResult{sv: sv, err: mergeErr}
	})
	wg.Wait()
	succeeded := 0
	for i := range results {
		if results[i].err == nil {
			succeeded++
		}
	}
	if succeeded != 1 {
		t.Fatalf("concurrent merges succeeded = %d, want 1", succeeded)
	}
	cur2, curErr := cf.svc.Current(cctx, cf.ws.ID)
	if curErr != nil {
		t.Fatalf("concurrent current: %v", curErr)
	}
	if cur2.Serial != 2 {
		t.Fatalf("concurrent serial = %d, want 2", cur2.Serial)
	}
	body := readBody(t, cf, cur2)
	hasA := strings.Contains(body, `"id":"a1"`)
	hasB := strings.Contains(body, `"id":"b1"`)
	if hasA == hasB {
		t.Fatalf("concurrent merged state = %s, want exactly one of a1/b1", body)
	}
}

// TestMergeAtomicCommit_LaterCommitFromSameSerialRefused creates two versions
// from the same current serial and merges them one after the other. The
// second merge commits from a serial that is no longer current, so it fails
// with ErrInstanceConflict and the serial stays at the serial of the first.
func TestMergeAtomicCommit_LaterCommitFromSameSerialRefused(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	pushPairBase(t, f, baseContent)
	upA := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	upB := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b1"}}]}]}`
	pendingA, err := f.svc.BeginState(
		workspace.WithJob(ctx, "job-a"), f.ws.ID, "alice", newState("l1", 2, upA), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin A: %v", err)
	}
	pendingB, err := f.svc.BeginState(
		workspace.WithJob(ctx, "job-b"), f.ws.ID, "alice", newState("l1", 2, upB), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin B: %v", err)
	}
	if _, err = f.svc.MergeStateUpload(ctx, pendingA.Version.ID, pendingA.Upload, strings.NewReader(upA)); err != nil {
		t.Fatalf("merge A: %v", err)
	}
	_, err = f.svc.MergeStateUpload(ctx, pendingB.Version.ID, pendingB.Upload, strings.NewReader(upB))
	if !errors.Is(err, workspace.ErrInstanceConflict) {
		t.Fatalf("merge B: %v, want ErrInstanceConflict", err)
	}
	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if cur.ID != pendingA.Version.ID || cur.Serial != 2 {
		t.Fatalf("current = %s serial %d, want %s serial 2", cur.ID, cur.Serial, pendingA.Version.ID)
	}
}

func checkCrashSafety(ctx context.Context, t *testing.T, f fixture) {
	t.Helper()

	curBefore, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("crash setup current: %v", err)
	}
	bad := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"bad"}}]}`
	_, err = mergeUpload(ctx, t, f, mergeInput{job: "job-a", content: bad, serial: 2})
	if err == nil {
		t.Fatal("crash setup bad upload succeeded, want refusal")
	}
	curAfter, curErr := f.svc.Current(ctx, f.ws.ID)
	if curErr != nil {
		t.Fatalf("crash current: %v", curErr)
	}
	if curAfter.ID != curBefore.ID || curAfter.Serial != curBefore.Serial {
		t.Fatalf("crash current changed: before %s serial %d", curBefore.ID, curBefore.Serial)
	}
}

func TestMergeAtomicCommit_NoHalfState(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	pushPairBase(t, f, baseContent)

	upA := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	if _, err := mergeUpload(ctx, t, f, mergeInput{job: "job-a", content: upA, serial: 2}); err != nil {
		t.Fatalf("merge A: %v", err)
	}
	conflictB := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a-conflict"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b2"}}]}]}`
	_, err := mergeUpload(ctx, t, f, mergeInput{job: "job-b", content: conflictB, serial: 2})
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
	checkConcurrentWinner(t, baseContent)
	checkCrashSafety(ctx, t, f)
}

func checkExpiryRefused(t *testing.T, baseContent, up string) {
	t.Helper()

	ef := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ectx := t.Context()
	if _, err := ef.svc.Lock(ectx, ef.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("expiry lock: %v", err)
	}
	if err := ef.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("expiry push base: %v", err)
	}
	ebase, err := ef.svc.Current(ectx, ef.ws.ID)
	if err != nil {
		t.Fatalf("expiry current: %v", err)
	}
	if _, err = ef.svc.Unlock(ectx, ef.ws.ID, "alice"); err != nil {
		t.Fatalf("expiry unlock: %v", err)
	}
	registerClaim(t, ef, "job-a", ebase.ID, "null_resource.a")
	if _, err = ef.svc.Lock(ectx, ef.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("expiry lock again: %v", err)
	}
	pending, err := ef.svc.BeginState(
		workspace.WithJob(ectx, "job-a"), ef.ws.ID, "alice", newState("l1", 2, up), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("expiry begin: %v", err)
	}
	reg, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: ef.store,
		Versions:   ef.store,
		Deleted:    ef.store,
		Manual:     nil,
		Store:      ef.claims,
		Now:        func() time.Time { return *ef.now },
		Lease:      0,
	})
	if err != nil {
		t.Fatalf("expiry registry: %v", err)
	}
	fence := namespace.Fence{Namespace: ef.ws.Ref.Namespace, FailoverVersion: 1}
	if _, err = reg.ReleaseByJob(ectx, fence, "job-a", *ef.now); err != nil {
		t.Fatalf("expiry end claim: %v", err)
	}
	_, err = ef.svc.MergeStateUpload(ectx, pending.Version.ID, pending.Upload, strings.NewReader(up))
	if !errors.Is(err, workspace.ErrClaimEnded) {
		t.Fatalf("expired claim: %v, want ErrClaimEnded", err)
	}
}

func newForeignFixture(t *testing.T, baseContent string) (fixture, context.Context) {
	t.Helper()

	ff := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	fctx := t.Context()
	if _, err := ff.svc.Lock(fctx, ff.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("foreign lock: %v", err)
	}
	if err := ff.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("foreign push base: %v", err)
	}
	if _, err := ff.svc.Current(fctx, ff.ws.ID); err != nil {
		t.Fatalf("foreign current: %v", err)
	}
	if _, err := ff.svc.Unlock(fctx, ff.ws.ID, "alice"); err != nil {
		t.Fatalf("foreign unlock: %v", err)
	}

	return ff, fctx
}

func checkForeignUploadPath(t *testing.T, baseContent, up string) {
	t.Helper()

	ff, fctx := newForeignFixture(t, baseContent)
	otherName, err := workspace.ParseName("other-workspace")
	if err != nil {
		t.Fatalf("other name: %v", err)
	}
	other, err := ff.svc.Create(fctx, workspace.Ref{Namespace: "acme", Name: otherName}, memPlacement("acme"))
	if err != nil {
		t.Fatalf("create other workspace: %v", err)
	}
	if _, err = ff.svc.Lock(fctx, other.ID, "alice", "apply"); err != nil {
		t.Fatalf("foreign lock other: %v", err)
	}
	otherBaseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[]}`
	otherPending, err := ff.svc.BeginState(
		fctx,
		other.ID,
		"alice",
		newState("l1", 1, otherBaseContent),
		authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("foreign begin other: %v", err)
	}
	uploadOther(fctx, t, ff, otherPending, otherBaseContent)
	otherBase, err := ff.svc.Current(fctx, other.ID)
	if err != nil {
		t.Fatalf("foreign other current: %v", err)
	}
	if _, err = ff.svc.Unlock(fctx, other.ID, "alice"); err != nil {
		t.Fatalf("foreign unlock other: %v", err)
	}
	registerForeignClaim(fctx, t, ff, other.ID, otherBase.ID)
	if _, err = ff.svc.Lock(fctx, ff.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("foreign lock again: %v", err)
	}
	foreignGot, err := mergeUpload(fctx, t, ff, mergeInput{job: "job-foreign", content: up, serial: 2})
	if err != nil {
		t.Fatalf("foreign claim: %v, want the plain upload path", err)
	}
	if foreignGot.Received.MD5 != foreignGot.MD5 {
		t.Fatal("foreign claim takes merge path, want plain upload")
	}
}

func uploadOther(
	fctx context.Context,
	t *testing.T,
	ff fixture,
	otherPending workspace.PendingState,
	otherBaseContent string,
) {
	t.Helper()

	_, err := ff.svc.Upload(
		fctx,
		otherPending.Version.ID,
		otherPending.Upload,
		strings.NewReader(otherBaseContent),
	)
	if err != nil {
		t.Fatalf("foreign upload other base: %v", err)
	}
}

func registerForeignClaim(
	fctx context.Context,
	t *testing.T,
	ff fixture,
	other workspace.ID,
	otherBase workspace.StateVersionID,
) {
	t.Helper()

	regOther, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: ff.store,
		Versions:   ff.store,
		Deleted:    ff.store,
		Manual:     nil,
		Store:      ff.claims,
		Now:        func() time.Time { return *ff.now },
		Lease:      0,
	})
	if err != nil {
		t.Fatalf("foreign registry: %v", err)
	}
	_, err = regOther.Register(fctx, &workspace.RegisterClaimRequest{
		WorkspaceID: other,
		Base:        otherBase,
		Addresses:   []string{"null_resource.a"},
		Replace:     false,
		Principal:   "alice",
		JobID:       "job-foreign",
		Trigger:     "",
		ViaJobToken: false,
		Audit:       claimMergeAudit(ff.ws.Ref.Namespace),
	}, namespace.Fence{Namespace: ff.ws.Ref.Namespace, FailoverVersion: 1})
	if err != nil {
		t.Fatalf("register foreign claim: %v", err)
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
	got, err := mergeUpload(ctx, t, f, mergeInput{job: "job-missing", content: up, serial: 2})
	if err != nil {
		t.Fatalf("job with no claim: %v, want the plain upload path", err)
	}
	if got.Received.MD5 != got.MD5 {
		t.Fatalf("job with no claim: receipt %x differs from MD5 %x, want a plain upload", got.Received.MD5, got.MD5)
	}

	checkExpiryRefused(t, baseContent, up)
	checkForeignUploadPath(t, baseContent, up)
}

func checkStrictProviderChanged(t *testing.T) {
	t.Helper()

	pf := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	pctx := t.Context()
	providerBaseContent := `{"version":4,"serial":1,"lineage":"l1","terraform_version":"1.6.0","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}]}`
	if _, err := pf.svc.Lock(pctx, pf.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("provider lock: %v", err)
	}
	if err := pf.push(t, newState("l1", 1, providerBaseContent), providerBaseContent); err != nil {
		t.Fatalf("provider push base: %v", err)
	}
	pbase, err := pf.svc.Current(pctx, pf.ws.ID)
	if err != nil {
		t.Fatalf("provider current: %v", err)
	}
	if _, err = pf.svc.Unlock(pctx, pf.ws.ID, "alice"); err != nil {
		t.Fatalf("provider unlock: %v", err)
	}
	registerClaim(t, pf, "job-a", pbase.ID, "null_resource.a")
	if _, err = pf.svc.Lock(pctx, pf.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("provider lock again: %v", err)
	}
	providerChanged := `{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.6.0","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"other\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}]}`
	_, err = mergeUpload(pctx, t, pf, mergeInput{job: "job-a", content: providerChanged, serial: 2})
	if !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("provider from resources: %v, want ErrWholeUnitLocked", err)
	}
}

func checkStrictLocalRun(t *testing.T, baseContent string) {
	t.Helper()

	lf := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	lctx := t.Context()
	if _, err := lf.svc.Lock(lctx, lf.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("local lock: %v", err)
	}
	if err := lf.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("local push base: %v", err)
	}
	lbase, err := lf.svc.Current(lctx, lf.ws.ID)
	if err != nil {
		t.Fatalf("local current: %v", err)
	}
	if _, err = lf.svc.Unlock(lctx, lf.ws.ID, "alice"); err != nil {
		t.Fatalf("local unlock: %v", err)
	}
	registerClaim(t, lf, "job-a", lbase.ID, "null_resource.a")
	registerWrapperClaim(lctx, t, lf, lbase.ID)
	if _, err = lf.svc.Lock(lctx, lf.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("local lock again: %v", err)
	}
	localUp := `{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.6.0","outputs":{},"resources":[]}`
	_, err = mergeUpload(lctx, t, lf, mergeInput{job: "job-a", content: localUp, serial: 2})
	if !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("local run without wrapper: %v, want ErrWholeUnitLocked", err)
	}
}

func registerWrapperClaim(lctx context.Context, t *testing.T, lf fixture, lbase workspace.StateVersionID) {
	t.Helper()

	reg, regErr := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: lf.store,
		Versions:   lf.store,
		Deleted:    lf.store,
		Manual:     nil,
		Store:      lf.claims,
		Now:        func() time.Time { return *lf.now },
		Lease:      0,
	})
	if regErr != nil {
		t.Fatalf("local registry: %v", regErr)
	}
	_, regErr = reg.Register(lctx, &workspace.RegisterClaimRequest{
		WorkspaceID: lf.ws.ID,
		Base:        lbase,
		Addresses:   []string{"null_resource.b"},
		Replace:     false,
		Principal:   "alice",
		JobID:       "",
		Trigger:     "",
		ViaJobToken: false,
		Audit:       claimMergeAudit(lf.ws.Ref.Namespace),
	}, namespace.Fence{Namespace: lf.ws.Ref.Namespace, FailoverVersion: 1})
	if regErr != nil {
		t.Fatalf("register wrapper claim: %v", regErr)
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

	strictCases := []struct {
		name    string
		content string
	}{
		{
			"data source",
			`{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.6.0","outputs":{},"resources":[{"mode":"data","type":"null_data_source","name":"d","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"d0"}}]}]}`,
		},
		{
			"root outputs",
			`{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.6.0","outputs":{"x":{"value":"1","type":"string"}},"resources":[]}`,
		},
		{
			"client-encrypted",
			`{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.6.0","outputs":{},"encrypted_data":"x","resources":[]}`,
		},
		{
			"version mismatch",
			`{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.7.0","outputs":{},"resources":[]}`,
		},
		{
			"lineage mismatch",
			`{"version":4,"serial":2,"lineage":"l2","terraform_version":"1.6.0","outputs":{},"resources":[]}`,
		},
	}
	for _, tc := range strictCases {
		_, err = mergeUpload(ctx, t, f, mergeInput{job: "job-a", content: tc.content, serial: 2})
		if !errors.Is(err, workspace.ErrWholeUnitLocked) {
			t.Fatalf("%s: %v, want ErrWholeUnitLocked", tc.name, err)
		}
	}

	// A provider that takes its settings from resources holds the
	// whole-unit lock: the same instance with a different provider is not
	// merged per instance.
	checkStrictProviderChanged(t)

	// A local run without the wrapper holds the whole-unit lock: while a
	// wrapper claim is accepted, a job merge is refused.
	checkStrictLocalRun(t, baseContent)
}

func checkCapabilityForcedMerge(t *testing.T, baseContent string) {
	t.Helper()

	ff := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	fctx := t.Context()
	if _, err := ff.svc.Lock(fctx, ff.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("force lock: %v", err)
	}
	if err := ff.push(t, newState("l1", 1, baseContent), baseContent); err != nil {
		t.Fatalf("force push base: %v", err)
	}
	fbase, err := ff.svc.Current(fctx, ff.ws.ID)
	if err != nil {
		t.Fatalf("force current: %v", err)
	}
	if _, err = ff.svc.Unlock(fctx, ff.ws.ID, "alice"); err != nil {
		t.Fatalf("force unlock: %v", err)
	}
	registerClaim(t, ff, "job-a", fbase.ID, "null_resource.a")
	if _, err = ff.svc.Lock(fctx, ff.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("force lock again: %v", err)
	}
	forcedUp := `{"version":4,"serial":2,"lineage":"l2","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a-forced"}}]}]}`
	enableForcedWrite(fctx, t, ff)
	forcedNew := workspace.NewState{Lineage: "l2", MD5: sum(forcedUp), Outputs: nil, Serial: 2, Force: true}
	pendingForced, err := ff.svc.BeginState(
		workspace.WithJob(fctx, "job-a"),
		ff.ws.ID,
		"alice",
		forcedNew,
		authority(forcedOnly(), noRecord),
	)
	if err != nil {
		t.Fatalf("force begin: %v", err)
	}
	got, err := ff.svc.MergeStateUpload(
		fctx,
		pendingForced.Version.ID,
		pendingForced.Upload,
		strings.NewReader(forcedUp),
	)
	if err != nil {
		t.Fatalf("forced merge: %v, want success with the fence checked", err)
	}
	if got.Serial != fbase.Serial+1 {
		t.Fatalf("forced serial = %d, want %d", got.Serial, fbase.Serial+1)
	}
}

func enableForcedWrite(fctx context.Context, t *testing.T, ff fixture) {
	t.Helper()

	_, err := ff.namespaces.SetOverrides(fctx, ff.ws.Ref.Namespace, namespace.Overrides{Forced: true, Unlocked: false})
	if err != nil {
		t.Fatalf("force namespace switch: %v", err)
	}
	if _, err = ff.svc.SetOverrides(fctx, ff.ws.ID, namespace.Overrides{Forced: true, Unlocked: false}); err != nil {
		t.Fatalf("force unit switch: %v", err)
	}
}

func checkCapabilityOrphan(t *testing.T) {
	t.Helper()

	of := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	octx := t.Context()
	orphanBase := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	pushPairBase(t, of, orphanBase)
	upA := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	if _, err := mergeUpload(octx, t, of, mergeInput{job: "job-a", content: upA, serial: 2}); err != nil {
		t.Fatalf("orphan setup merge A: %v", err)
	}
	before := listStateBlobs(t, of.blobs, of.ws.ID)
	conflict := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a-conflict"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b2"}}]}]}`
	_, err := mergeUpload(octx, t, of, mergeInput{job: "job-b", content: conflict, serial: 2})
	if !errors.Is(err, workspace.ErrInstanceConflict) && !errors.Is(err, workspace.ErrOutsideClaim) {
		t.Fatalf("orphan conflict: %v, want ErrInstanceConflict or ErrOutsideClaim", err)
	}
	after := listStateBlobs(t, of.blobs, of.ws.ID)
	if len(after) != len(before) {
		t.Fatalf("orphan blobs: before %d, after %d, want no new blob", len(before), len(after))
	}
	cur, err := of.svc.Current(octx, of.ws.ID)
	if err != nil {
		t.Fatalf("orphan current: %v", err)
	}
	if cur.Serial != 2 {
		t.Fatalf("orphan serial = %d, want 2", cur.Serial)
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

	// A forced upload under a claim skips the lineage check but still
	// checks the fence and the lock: it merges and finalizes.
	checkCapabilityForcedMerge(t, baseContent)

	// A refused merge leaves no orphan: after an instance conflict the
	// current version is unchanged and no new blob remains reachable.
	checkCapabilityOrphan(t)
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
func checkRetryOriginal(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	pending, merged := mergedUpload(t, f)
	ctx := t.Context()
	if merged.Received.Size != int64(len(mergeRequest)) || merged.Received.MD5 != rawSum(mergeRequest) {
		t.Fatalf("receipt = %v, want the MD5 and size of the request", merged.Received)
	}
	again, err := f.svc.MergeStateUpload(
		ctx,
		pending.Version.ID,
		pending.Upload,
		strings.NewReader(mergeRequest),
	)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if again.ID != merged.ID || again.Serial != merged.Serial {
		t.Fatalf("retry = %s serial %d, want %s serial %d", again.ID, again.Serial, merged.ID, merged.Serial)
	}
	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil || cur.ID != merged.ID || cur.Serial != 2 {
		t.Fatalf(
			"current = %s serial %d, %v; want %s serial 2 (no second merge)",
			cur.ID,
			cur.Serial,
			err,
			merged.ID,
		)
	}
}

func checkRetryDenied(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	pending, _ := mergedUpload(t, f)
	_, err := f.svc.MergeStateUpload(
		t.Context(),
		pending.Version.ID,
		pending.Upload,
		strings.NewReader(mergeRequest+" "),
	)
	if !errors.Is(err, workspace.ErrUploadDenied) {
		t.Fatalf("retry with other bytes: %v, want ErrUploadDenied", err)
	}
}

func checkRetryZeroReceipt(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	pending, err := f.svc.BeginState(
		ctx,
		f.ws.ID,
		"alice",
		newState("l1", 1, mergeBase),
		authority(forcedOnly(), noRecord),
	)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	done, err := f.svc.Upload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeBase))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	clearUploadReceipt(t, f, done.ID)
	_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeBase))
	if !errors.Is(err, workspace.ErrUploadDenied) {
		t.Fatalf("retry of a zero receipt: %v, want ErrUploadDenied", err)
	}
}

func clearUploadReceipt(t *testing.T, f fixture, id workspace.StateVersionID) {
	t.Helper()

	// A restored version has no receipt: clear the one the upload kept.
	f.store.mu.Lock()
	stored := f.store.versions[id]
	stored.Received = workspace.UploadReceipt{MD5: [16]byte{}, Size: 0}
	f.store.versions[id] = stored
	f.store.mu.Unlock()
}

func checkRetryTampered(t *testing.T) {
	t.Helper()

	ctx := t.Context()
	blobs, _ := openDirBlobs(t)
	f := newFixtureSized(t, blobs, blobguardtest.None{}, nil, 1<<20)
	_, merged := mergedUpload(t, f)
	sealed, err := f.secrets.SealState(
		ctx, f.ws.Ref.Namespace, f.ws.ID.String(), string(merged.ID), strings.NewReader("tampered"),
	)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	tampered, err := io.ReadAll(sealed)
	if err != nil {
		t.Fatalf("read sealed: %v", err)
	}
	if err = blobs.Delete(ctx, merged.Content); err != nil {
		t.Fatalf("delete blob: %v", err)
	}
	if err = blobs.Put(ctx, merged.Content, bytes.NewReader(tampered)); err != nil {
		t.Fatalf("tamper blob: %v", err)
	}
	rc, err := f.svc.Open(ctx, merged)
	if err == nil {
		_, err = io.Copy(io.Discard, rc)
		err = errors.Join(err, rc.Close())
	}
	if !errors.Is(err, workspace.ErrStoredContentMismatch) {
		t.Fatalf("open of a changed blob: %v, want ErrStoredContentMismatch", err)
	}
}

func TestMergeRetry_ComparesUploadReceipt(t *testing.T) {
	t.Parallel()

	t.Run("a: the original request bytes return the published version", func(t *testing.T) {
		t.Parallel()

		checkRetryOriginal(t)
	})

	t.Run("b: other bytes are denied", func(t *testing.T) {
		t.Parallel()

		checkRetryDenied(t)
	})

	t.Run("c: a version with a zero receipt denies even bytes that match its MD5 and size", func(t *testing.T) {
		t.Parallel()

		checkRetryZeroReceipt(t)
	})

	t.Run("d: a changed stored blob fails Open with ErrStoredContentMismatch", func(t *testing.T) {
		t.Parallel()

		checkRetryTampered(t)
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
type findClaimCase struct {
	job     string
	end     bool
	wantErr error
	merged  bool
}

func checkFindClaimTableCase(t *testing.T, tc findClaimCase) {
	t.Helper()

	job, end, wantErr, merged := tc.job, tc.end, tc.wantErr, tc.merged
	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	claimedFixture(t, f)
	ctx := t.Context()
	if end {
		endClaimOfJob(ctx, t, f, "job-a")
	}
	declCtx := ctx
	if job != "" {
		declCtx = workspace.WithJob(ctx, job)
	}
	pending, err := f.svc.BeginState(
		declCtx, f.ws.ID, "alice", newState("l1", 2, mergeRequest), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	got, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if wantErr != nil {
		if !errors.Is(err, wantErr) || errors.Is(err, workspace.ErrClaimRequired) {
			t.Fatalf("upload: %v, want %v and not ErrClaimRequired", err, wantErr)
		}
		return
	}
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if differs := got.MD5 != got.Received.MD5; differs != merged {
		t.Fatalf("merged = %v, want %v (MD5 %x, receipt %x)", differs, merged, got.MD5, got.Received.MD5)
	}
}

func endClaimOfJob(ctx context.Context, t *testing.T, f fixture, job string) {
	t.Helper()

	reg, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: f.store, Versions: f.store, Deleted: f.store, Manual: nil,
		Store: f.claims, Now: func() time.Time { return *f.now }, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	fence := namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}
	if _, err = reg.ReleaseByJob(ctx, fence, job, *f.now); err != nil {
		t.Fatalf("end claim: %v", err)
	}
}

// checkFindClaimNewest ends the first claim of job-a and registers a second
// claim for job-a. The lookup takes the newest claim, so the upload merges
// and does not answer ErrClaimEnded from the older claim.
func checkFindClaimNewest(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := claimedFixture(t, f)
	ctx := t.Context()
	endClaimOfJob(ctx, t, f, "job-a")
	if _, err := f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	registerClaim(t, f, "job-a", base.ID, "null_resource.a")
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}
	pending, err := f.svc.BeginState(
		workspace.WithJob(ctx, "job-a"), f.ws.ID, "alice",
		newState("l1", 2, mergeRequest), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	got, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if err != nil {
		t.Fatalf("upload: %v, want the merge of the newest claim", err)
	}
	if got.MD5 == got.Received.MD5 {
		t.Fatalf("merged = false, want true (MD5 %x, receipt %x)", got.MD5, got.Received.MD5)
	}
}

func checkFindClaimLockID(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	claimedFixture(t, f)
	ctx := t.Context()
	pending, err := f.svc.BeginState(
		workspace.WithJob(ctx, "job-b"), f.ws.ID, "alice",
		newState("l1", 2, mergeRequest), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if pending.Version.LockID == "" {
		t.Fatal("version has no LockID, want the lock ID of the declare")
	}
	got, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if got.MD5 != got.Received.MD5 {
		t.Fatalf("merged = true, want false (MD5 %x, receipt %x)", got.MD5, got.Received.MD5)
	}
}

func checkFindClaimUnlocked(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	claimedFixture(t, f)
	ctx := t.Context()
	_, err := f.namespaces.SetOverrides(ctx, f.ws.Ref.Namespace, namespace.Overrides{Forced: false, Unlocked: true})
	if err != nil {
		t.Fatalf("namespace switch: %v", err)
	}
	if _, err = f.svc.SetOverrides(ctx, f.ws.ID, namespace.Overrides{Forced: false, Unlocked: true}); err != nil {
		t.Fatalf("unit switch: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock for unlocked write: %v", err)
	}
	pending, err := f.svc.BeginState(
		workspace.WithJob(ctx, "job-a"), f.ws.ID, "alice",
		newState("l1", 2, mergeRequest), authority(namespace.Overrides{Forced: false, Unlocked: true}, noRecord),
	)
	if err != nil {
		t.Fatalf("begin unlocked: %v", err)
	}
	if !pending.Version.UnlockedWrite {
		t.Fatal("version is not an unlocked write")
	}
	got, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if got.MD5 != got.Received.MD5 {
		t.Fatalf("merged = true, want false (MD5 %x, receipt %x)", got.MD5, got.Received.MD5)
	}
}

func checkFindClaimForeign(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	claimedFixture(t, f)
	ctx := t.Context()
	otherName, err := workspace.ParseName("other-upload-path")
	if err != nil {
		t.Fatalf("other name: %v", err)
	}
	other, err := f.svc.Create(ctx, workspace.Ref{Namespace: "acme", Name: otherName}, memPlacement("acme"))
	if err != nil {
		t.Fatalf("create other: %v", err)
	}
	if _, err = f.svc.Lock(ctx, other.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock other: %v", err)
	}
	otherBaseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[]}`
	otherPending, err := f.svc.BeginState(
		ctx,
		other.ID,
		"alice",
		newState("l1", 1, otherBaseContent),
		authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin other: %v", err)
	}
	_, err = f.svc.Upload(ctx, otherPending.Version.ID, otherPending.Upload, strings.NewReader(otherBaseContent))
	if err != nil {
		t.Fatalf("upload other base: %v", err)
	}
	otherBase, err := f.svc.Current(ctx, other.ID)
	if err != nil {
		t.Fatalf("other current: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, other.ID, "alice"); err != nil {
		t.Fatalf("unlock other: %v", err)
	}
	registerForeignUploadClaim(ctx, t, f, other.ID, otherBase.ID)
	pending, err := f.svc.BeginState(
		workspace.WithJob(ctx, "job-foreign"), f.ws.ID, "alice",
		newState("l1", 2, mergeRequest), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	got, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if got.MD5 != got.Received.MD5 {
		t.Fatalf("merged = true, want false (MD5 %x, receipt %x)", got.MD5, got.Received.MD5)
	}
}

func registerForeignUploadClaim(
	ctx context.Context,
	t *testing.T,
	f fixture,
	other workspace.ID,
	otherBase workspace.StateVersionID,
) {
	t.Helper()

	reg, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: f.store, Versions: f.store, Deleted: f.store, Manual: nil,
		Store: f.claims, Now: func() time.Time { return *f.now }, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	_, err = reg.Register(ctx, &workspace.RegisterClaimRequest{
		WorkspaceID: other, Base: otherBase, Addresses: []string{"null_resource.a"},
		Replace: false, Principal: "alice", JobID: "job-foreign", Trigger: "", ViaJobToken: false,
		Audit: claimMergeAudit(f.ws.Ref.Namespace),
	}, namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1})
	if err != nil {
		t.Fatalf("register foreign claim: %v", err)
	}
}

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
		{
			name:    "an ended claim is ErrClaimEnded",
			job:     "job-a",
			end:     true,
			wantErr: workspace.ErrClaimEnded,
			merged:  false,
		},
		{name: "a job with no claim takes the upload path", job: "job-b", end: false, wantErr: nil, merged: false},
		{name: "a version with no job takes the upload path", job: "", end: false, wantErr: nil, merged: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkFindClaimTableCase(t, findClaimCase{job: tc.job, end: tc.end, wantErr: tc.wantErr, merged: tc.merged})
		})
	}

	t.Run("the newest claim of the job selects the path", func(t *testing.T) {
		t.Parallel()

		checkFindClaimNewest(t)
	})

	t.Run("a version with a LockID takes the upload path", func(t *testing.T) {
		t.Parallel()

		checkFindClaimLockID(t)
	})

	t.Run("an unlocked write takes the upload path", func(t *testing.T) {
		t.Parallel()

		checkFindClaimUnlocked(t)
	})

	t.Run("a version whose claim is on another workspace takes the upload path", func(t *testing.T) {
		t.Parallel()

		checkFindClaimForeign(t)
	})
}

// TestServeClaimBase proves reads under a claim come from the named base
// and reads without a claim come from latest.
type serveClaimSetup struct {
	fix  fixture
	base workspace.StateVersion
	cur  workspace.StateVersion
}

func setupServeClaim(t *testing.T, baseContent, currentContent string) serveClaimSetup {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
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
	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}
	pending, err := f.svc.BeginState(
		ctx,
		f.ws.ID,
		"alice",
		newState("l1", 2, currentContent),
		authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin current: %v", err)
	}
	if _, err = f.svc.Upload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(currentContent)); err != nil {
		t.Fatalf("push current: %v", err)
	}
	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}

	return serveClaimSetup{fix: f, base: base, cur: cur}
}

func TestServeClaimBase(t *testing.T) {
	t.Parallel()

	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[]}`
	currentContent := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[]}`
	setup := setupServeClaim(t, baseContent, currentContent)
	f, base, cur := setup.fix, setup.base, setup.cur
	ctx := t.Context()
	got, err := f.svc.ReadStateForClaim(ctx, f.ws.ID, "job-a")
	if err != nil {
		t.Fatalf("ReadStateForClaim: %v", err)
	}
	if got.ID != base.ID {
		t.Fatalf("claim read = %s, want base %s", got.ID, base.ID)
	}
	latest, err := f.svc.ReadStateForClaim(ctx, f.ws.ID, "")
	if err != nil {
		t.Fatalf("latest read: %v", err)
	}
	if latest.ID != cur.ID {
		t.Fatalf("latest = %s, want current %s", latest.ID, cur.ID)
	}
}

// TestMergeDisjoint proves two disjoint uploads merge without loss.
func TestMergeDisjoint(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	pushPairBase(t, f, baseContent)
	upA := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	upB := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b1"}}]}]}`
	if _, err := mergeUpload(ctx, t, f, mergeInput{job: "job-a", content: upA, serial: 2}); err != nil {
		t.Fatalf("merge A: %v", err)
	}
	if _, err := mergeUpload(ctx, t, f, mergeInput{job: "job-b", content: upB, serial: 2}); err != nil {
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

// TestStrictCase proves a strict whole-unit case holds the whole-unit lock.
func TestStrictCase(t *testing.T) {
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
	strict := `{"version":4,"serial":2,"lineage":"l1","terraform_version":"1.6.0","outputs":{"x":{"value":"1","type":"string"}},"resources":[]}`
	_, err = mergeUpload(ctx, t, f, mergeInput{job: "job-a", content: strict, serial: 2})
	if !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("strict: %v, want ErrWholeUnitLocked", err)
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
