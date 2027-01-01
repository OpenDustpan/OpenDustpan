package workspace_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var (
	// errStoreCrashed stands in for a store that fails at the commit step.
	errStoreCrashed = errors.New("store crashed at commit")
	// errTouchStoreDown stands in for a store that cannot write a touch.
	errTouchStoreDown = errors.New("touch store down")
)

// mergeFixtureDeps returns the stores of a merge fixture: blobs in a
// directory, no blob guard and a state size limit of 1 MiB.
func mergeFixtureDeps(t *testing.T) fixtureDeps {
	t.Helper()

	return fixtureDeps{blobs: openFixtureBlobs(t), guard: blobguardtest.None{}, wait: nil, maxState: 1 << 20}
}

type mergeInput struct {
	job     string
	content string
	serial  int64
}

// asLockedJob gives the lock of the workspace of f to the job, and returns the context of a
// request of that job. The tofu of each job takes the lock with its own job token, and a
// job writes only under its own lock. An empty job is the person who holds the lock.
func asLockedJob(ctx context.Context, t *testing.T, f fixture, job string) context.Context {
	t.Helper()

	setJobLock(f, job)
	return asJob(ctx, job)
}

// setJobLock assigns the fixture lock to the job that uploads next.
func setJobLock(f fixture, job string) {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()

	w := f.store.workspaces[f.ws.ID]
	w.Lock.JobID = job
	f.store.workspaces[f.ws.ID] = w
}

func mergeUpload(ctx context.Context, t *testing.T, f fixture, in mergeInput) (workspace.StateVersion, error) {
	t.Helper()

	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err == nil {
		in.serial = cur.Serial + 1
	} else if !errors.Is(err, workspace.ErrNoState) {
		return workspace.StateVersion{}, err
	}
	// OpenTofu declares the serial of the document that it uploads.
	in.content = strings.Replace(in.content, `"serial":2`, fmt.Sprintf(`"serial":%d`, in.serial), 1)
	pending, err := f.svc.BeginState(
		asLockedJob(ctx, t, f, in.job),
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
			Lock:         workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""},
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
		Workspaces:    f.store,
		Versions:      f.store,
		Deleted:       f.store,
		Manual:        nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         f.claims,
		Clock:         nil,
		Now:           func() time.Time { return *f.now },
		Lease:         0,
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
		Workspaces:    f.store,
		Versions:      f.store,
		Deleted:       f.store,
		Manual:        nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         f.claims,
		Clock:         nil,
		Now:           func() time.Time { return *f.now },
		Lease:         0,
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

	if err := tryRegister(t, f, plannedJob{plans: claimplantest.Managed, job: job}, base, addrs...); err != nil {
		t.Fatalf("register claim %s: %v", job, err)
	}
}

// plannedJob is a job and the reader of its stored plan.
type plannedJob struct {
	plans claimplantest.Plans
	job   string
}

// tryRegister registers a claim of the job and returns the error. No address
// means null_resource.a.
func tryRegister(
	t *testing.T, f fixture, planned plannedJob, base workspace.StateVersionID, addrs ...string,
) error {
	t.Helper()

	reg, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces:    f.store,
		Versions:      f.store,
		Deleted:       f.store,
		Manual:        nil,
		Plans:         planned.plans,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         f.claims,
		Clock:         nil,
		Now:           func() time.Time { return *f.now },
		Lease:         0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	if len(addrs) == 0 {
		addrs = []string{"null_resource.a"}
	}
	_, err = reg.Register(t.Context(), &workspace.RegisterClaimRequest{
		WorkspaceID: f.ws.ID,
		Base:        base,
		Addresses:   addrs,
		Replace:     false,
		Principal:   "alice",
		JobID:       planned.job,
		Trigger:     "",
		ViaJobToken: false,
		Audit:       claimMergeAudit(f.ws.Ref.Namespace),
	}, namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1})
	return err
}

// pushPairBase pushes baseContent as the state of f, then registers one apply
// claim for each of null_resource.a and null_resource.b on that state. The claim
// of null_resource.b also names moreOfB. The
// workspace is left locked by alice, as an apply holds it. It returns the base.
func pushPairBase(t *testing.T, f fixture, baseContent string, moreOfB ...string) workspace.StateVersion {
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
	registerClaim(t, f, "job-b", base.ID, append([]string{"null_resource.b"}, moreOfB...)...)
	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}

	return base
}

// injectClaimB stores an accepted claim of job-b on addrs with the base
// directly in the claim store of f. It skips the overlap and touched-base
// checks of the registry, as if they failed, so a test reaches the
// per-instance conflict check of the merge, which does not rely on them.
func injectClaimB(t *testing.T, f fixture, base workspace.StateVersionID, addrs ...string) {
	t.Helper()

	const job = "job-b"

	ctx := t.Context()
	fence := namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}
	claim := workspace.Claim{
		ID:               "clm-injected-" + job,
		WorkspaceID:      f.ws.ID,
		Base:             base,
		Addresses:        workspace.NormalizeClaimAddresses(addrs),
		Principal:        "alice",
		JobID:            job,
		Trigger:          "",
		State:            workspace.ClaimAccepted,
		BlockerID:        "",
		OverlapAddress:   "",
		StartedAt:        *f.now,
		EndedAt:          time.Time{},
		LeaseEndsAt:      time.Time{},
		RenewedAt:        time.Time{},
		LastClientSerial: nil,
		StrictCase:       workspace.StrictNone,
		RefusalCase:      workspace.StrictNone,
		PlanID:           claimplantest.ManagedID(job),
		NoState:          false,
	}
	err := f.claims.WithClaims(ctx, f.ws.ID, fence, func(tx workspace.ClaimTx) error {
		return tx.Insert(ctx, claim, claimMergeAudit(f.ws.Ref.Namespace))
	})
	if err != nil {
		t.Fatalf("inject claim of %s: %v", job, err)
	}
}

// requireUnchanged fails t unless the current version of f is still want and
// the version pending is still pending.
func requireUnchanged(t *testing.T, f fixture, want workspace.StateVersion, pending workspace.StateVersionID) {
	t.Helper()

	cur, err := f.svc.Current(t.Context(), f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if cur.ID != want.ID || cur.Serial != want.Serial {
		t.Fatalf("current = %s serial %d, want %s serial %d", cur.ID, cur.Serial, want.ID, want.Serial)
	}
	f.store.mu.Lock()
	stored, ok := f.store.versions[pending]
	f.store.mu.Unlock()
	if !ok || stored.Status != workspace.StatusPending {
		t.Fatalf("version %s = %v (found %v), want pending", pending, stored.Status, ok)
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
	base := pushPairBase(t, rf, baseWithA)
	upA := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]}]}`
	if _, err := mergeUpload(ctx, t, rf, mergeInput{job: "job-a", content: upA, serial: 2}); err != nil {
		t.Fatalf("replacement setup merge A: %v", err)
	}
	// job-b holds a claim on the instance too, so the refusal comes from the
	// per-instance conflict check and not from the claim set.
	injectClaimB(t, rf, base.ID, "null_resource.a")
	replacement := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a-replaced"},"deposed_key":"x"}]}]}`
	_, err := mergeUpload(ctx, t, rf, mergeInput{job: "job-b", content: replacement, serial: 3})
	if !errors.Is(err, workspace.ErrInstanceConflict) {
		t.Fatalf("replacement: %v, want ErrInstanceConflict", err)
	}
}

func checkDeleteRefused(t *testing.T) {
	t.Helper()

	ctx := t.Context()
	df := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	baseWithAB := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	base := pushPairBase(t, df, baseWithAB)
	upA2 := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	if _, err := mergeUpload(ctx, t, df, mergeInput{job: "job-a", content: upA2, serial: 2}); err != nil {
		t.Fatalf("delete setup merge A: %v", err)
	}
	injectClaimB(t, df, base.ID, "null_resource.a")
	deleted := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	_, err := mergeUpload(ctx, t, df, mergeInput{job: "job-b", content: deleted, serial: 2})
	if !errors.Is(err, workspace.ErrInstanceConflict) {
		t.Fatalf("delete: %v, want ErrInstanceConflict", err)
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
	base := pushPairBase(t, cf, baseContent)
	// Both jobs change null_resource.a: job-b holds a claim on it too, so the
	// loser fails at the compare-and-swap of the commit, or at the
	// per-instance check when it reads the commit of the winner.
	injectClaimB(t, cf, base.ID, "null_resource.a")
	cctx := t.Context()
	upA2 := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	upB2 := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a2"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	pendingA, err := cf.svc.BeginState(
		asLockedJob(cctx, t, cf, "job-a"), cf.ws.ID, "alice", newState("l1", 2, upA2), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("concurrent begin A: %v", err)
	}
	pendingB, beginErr := cf.svc.BeginState(
		asLockedJob(cctx, t, cf, "job-b"), cf.ws.ID, "alice", newState("l1", 2, upB2), authority(forcedOnly(), nil),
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
			continue
		}
		if !errors.Is(results[i].err, workspace.ErrInstanceConflict) {
			t.Fatalf("concurrent loser: %v, want ErrInstanceConflict", results[i].err)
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
	hasB := strings.Contains(body, `"id":"a2"`)
	if hasA == hasB {
		t.Fatalf("concurrent merged state = %s, want exactly one of a1/a2", body)
	}
}

// TestMergeAtomicCommit_DisjointLaterCommitMerges creates two versions from
// the same current serial and merges them one after the other. The changes
// are disjoint, so the second merge commits on top of the first with the
// next serial, and the state holds both changes.
func TestMergeAtomicCommit_DisjointLaterCommitMerges(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	pushPairBase(t, f, baseContent)
	upA := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	upB := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b1"}}]}]}`
	pendingA, err := f.svc.BeginState(
		asLockedJob(ctx, t, f, "job-a"), f.ws.ID, "alice", newState("l1", 2, upA), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin A: %v", err)
	}
	pendingB, err := f.svc.BeginState(
		asLockedJob(ctx, t, f, "job-b"), f.ws.ID, "alice", newState("l1", 2, upB), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin B: %v", err)
	}
	if _, err = f.svc.MergeStateUpload(ctx, pendingA.Version.ID, pendingA.Upload, strings.NewReader(upA)); err != nil {
		t.Fatalf("merge A: %v", err)
	}
	merged, err := f.svc.MergeStateUpload(ctx, pendingB.Version.ID, pendingB.Upload, strings.NewReader(upB))
	if err != nil {
		t.Fatalf("merge B: %v, want a merge on top of A", err)
	}
	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if cur.ID != merged.ID || cur.Serial != 3 {
		t.Fatalf("current = %s serial %d, want %s serial 3", cur.ID, cur.Serial, merged.ID)
	}
	body := readBody(t, f, cur)
	if !strings.Contains(body, `"id":"a1"`) || !strings.Contains(body, `"id":"b1"`) {
		t.Fatalf("merged state = %s, want a1 and b1", body)
	}
}

// checkTruncatedUploadRefused sends state JSON that ends early under a claim
// and expects a refusal with the current version unchanged.
func checkTruncatedUploadRefused(ctx context.Context, t *testing.T, f fixture) {
	t.Helper()

	curBefore, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("truncated setup current: %v", err)
	}
	bad := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"bad"}}]}`
	_, err = mergeUpload(ctx, t, f, mergeInput{job: "job-a", content: bad, serial: 2})
	if !errors.Is(err, workspace.ErrInvalidState) {
		t.Fatalf("truncated upload: %v, want ErrInvalidState", err)
	}
	curAfter, curErr := f.svc.Current(ctx, f.ws.ID)
	if curErr != nil {
		t.Fatalf("truncated current: %v", curErr)
	}
	if curAfter.ID != curBefore.ID || curAfter.Serial != curBefore.Serial {
		t.Fatalf("truncated current changed: before %s serial %d", curBefore.ID, curBefore.Serial)
	}
}

// checkCrashAtCommit makes the commit of a merge fail with an unknown outcome,
// as a crash of the store at the commit step would, and expects the prior
// current version with the new version still pending.
func checkCrashAtCommit(t *testing.T, baseContent string) {
	t.Helper()

	ctx := t.Context()
	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := pushPairBase(t, f, baseContent)
	up := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	pending, err := f.svc.BeginState(
		asLockedJob(ctx, t, f, "job-a"), f.ws.ID, "alice", newState("l1", 2, up), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("crash begin: %v", err)
	}
	crash := errStoreCrashed
	f.store.mu.Lock()
	f.store.failFinalize = crash
	f.store.mu.Unlock()
	_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(up))
	if !errors.Is(err, crash) {
		t.Fatalf("crash at commit: %v, want the store failure", err)
	}
	requireUnchanged(t, f, base, pending.Version.ID)
}

func TestMergeAtomicCommit_NoHalfState(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	baseContent := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	base := pushPairBase(t, f, baseContent)

	upA := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	if _, err := mergeUpload(ctx, t, f, mergeInput{job: "job-a", content: upA, serial: 2}); err != nil {
		t.Fatalf("merge A: %v", err)
	}
	injectClaimB(t, f, base.ID, "null_resource.a", "null_resource.b")
	conflictB := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a-conflict"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b2"}}]}]}`
	_, err := mergeUpload(ctx, t, f, mergeInput{job: "job-b", content: conflictB, serial: 2})
	if !errors.Is(err, workspace.ErrInstanceConflict) {
		t.Fatalf("merge B conflict: %v, want ErrInstanceConflict", err)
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
	checkTruncatedUploadRefused(ctx, t, f)
	checkCrashAtCommit(t, baseContent)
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
		asLockedJob(ectx, t, ef, "job-a"), ef.ws.ID, "alice", newState("l1", 2, up), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("expiry begin: %v", err)
	}
	reg, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces:    ef.store,
		Versions:      ef.store,
		Deleted:       ef.store,
		Manual:        nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         ef.claims,
		Clock:         nil,
		Now:           func() time.Time { return *ef.now },
		Lease:         0,
	})
	if err != nil {
		t.Fatalf("expiry registry: %v", err)
	}
	fence := namespace.Fence{Namespace: ef.ws.Ref.Namespace, FailoverVersion: 1}
	if _, err = reg.ReleaseByJob(ectx, fence, "job-a", workspace.ClaimEndedByJob, *ef.now); err != nil {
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
		Workspaces:    ff.store,
		Versions:      ff.store,
		Deleted:       ff.store,
		Manual:        nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         ff.claims,
		Clock:         nil,
		Now:           func() time.Time { return *ff.now },
		Lease:         0,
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
	checkFenceMismatchRefused(t)
	checkLeaseExpiredRefused(t)
}

// failOver makes the namespace of f take the failover version 2 in the store,
// as a failover that lands between the fence read of a write and its commit.
func failOver(f fixture) {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()

	ns := f.store.namespaces[f.ws.Ref.Namespace]
	ns.FailoverVersion = 2
	f.store.namespaces[f.ws.Ref.Namespace] = ns
}

// checkFenceMismatchRefused lands a failover between the fence read of a
// claim-bound merge and its commit: the commit carries the fence of failover
// version 1 while the namespace holds version 2. The store refuses it with
// ErrFenced and the state does not change.
func checkFenceMismatchRefused(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := claimedFixture(t, f)
	ctx := t.Context()
	pending, err := f.svc.BeginState(
		asLockedJob(ctx, t, f, "job-a"),
		f.ws.ID,
		"alice",
		newState("l1", 2, mergeRequest),
		authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("fence begin: %v", err)
	}
	f.store.beforeFinalize = func(workspace.StateVersion) { failOver(f) }
	_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("mismatched fence: %v, want namespace.ErrFenced", err)
	}
	requireUnchanged(t, f, base, pending.Version.ID)
}

// checkLeaseExpiredRefused hands the merge an accepted claim of job-a whose
// lease ended, as a store row that breaks the rule that a job claim has no
// lease would. The merge refuses it with ErrClaimEnded.
func checkLeaseExpiredRefused(t *testing.T) {
	t.Helper()

	var now *time.Time
	f := newFixtureClaims(t, mergeFixtureDeps(t),
		func(inner *workspace.MemoryClaimStore) workspace.ClaimStore {
			return &hostileClaimStore{MemoryClaimStore: inner, list: func(claims []workspace.Claim) []workspace.Claim {
				for i := range claims {
					if claims[i].JobID == "job-a" {
						claims[i].LeaseEndsAt = now.Add(-time.Minute)
					}
				}
				return claims
			}}
		})
	now = f.now
	base := claimedFixture(t, f)
	ctx := t.Context()
	pending, err := f.svc.BeginState(
		asLockedJob(ctx, t, f, "job-a"),
		f.ws.ID,
		"alice",
		newState("l1", 2, mergeRequest),
		authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("lease begin: %v", err)
	}
	_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if !errors.Is(err, workspace.ErrClaimEnded) {
		t.Fatalf("expired lease: %v, want ErrClaimEnded", err)
	}
	requireUnchanged(t, f, base, pending.Version.ID)
}

// hostileClaimStore wraps the memory claim store of a fixture. list, when set,
// changes the claims that ListClaims returns, as a hostile store row would.
type hostileClaimStore struct {
	*workspace.MemoryClaimStore

	list func([]workspace.Claim) []workspace.Claim
}

// ListClaims implements workspace.ClaimStore.
func (h *hostileClaimStore) ListClaims(ctx context.Context, ws workspace.ID) ([]workspace.Claim, error) {
	claims, err := h.MemoryClaimStore.ListClaims(ctx, ws)
	if err != nil || h.list == nil {
		return claims, err
	}

	return h.list(claims), nil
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

// checkStrictLocalRun sends a write that no job token declared, a local run
// without the wrapper, while the claim of the runner job job-a is accepted.
// The write holds the whole-unit lock.
func checkStrictLocalRun(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := claimedFixture(t, f)
	ctx := t.Context()
	pending, err := f.svc.BeginState(
		ctx,
		f.ws.ID,
		"alice",
		newState("l1", 2, mergeRequest),
		authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("local begin: %v", err)
	}
	if pending.Version.Origin.Job != "" {
		t.Fatalf("version job = %q, want none", pending.Version.Origin.Job)
	}
	_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("local run without a job credential: %v, want ErrWholeUnitLocked", err)
	}
	requireUnchanged(t, f, base, pending.Version.ID)
}

// checkStrictWrapperClaim merges a job upload while a claim of the local
// wrapper is accepted. The merge holds the whole-unit lock.
func checkStrictWrapperClaim(t *testing.T, baseContent string) {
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
		t.Fatalf("job merge under a wrapper claim: %v, want ErrWholeUnitLocked", err)
	}
}

func registerWrapperClaim(lctx context.Context, t *testing.T, lf fixture, lbase workspace.StateVersionID) {
	t.Helper()

	reg, regErr := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces:    lf.store,
		Versions:      lf.store,
		Deleted:       lf.store,
		Manual:        nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         lf.claims,
		Clock:         nil,
		Now:           func() time.Time { return *lf.now },
		Lease:         0,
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

	// A local run without the wrapper holds the whole-unit lock: while the
	// claim of a runner job is accepted, a write with no job token is refused.
	checkStrictLocalRun(t)

	// While a wrapper claim is accepted, a job merge is refused.
	checkStrictWrapperClaim(t, baseContent)

	// The lineage of the current state drifted from the base of the claim.
	checkStrictLineageDrift(t)
}

// checkStrictLineageDrift moves the current state to another lineage after
// the claim of job-a took its base. An upload in the lineage of the current
// state holds the whole-unit lock, because the base and the current state
// differ in lineage.
func checkStrictLineageDrift(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	claimedFixture(t, f)
	ctx := t.Context()
	enableForcedWrite(ctx, t, f)
	drifted := `{"version":4,"serial":2,"lineage":"l2","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}]}`
	forced := workspace.NewState{Lineage: "l2", MD5: sum(drifted), Outputs: nil, Serial: 2, Force: true}
	if err := f.push(t, forced, drifted); err != nil {
		t.Fatalf("push drifted state: %v", err)
	}
	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	up := `{"version":4,"serial":3,"lineage":"l2","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]}]}`
	pending, err := f.svc.BeginState(
		asLockedJob(ctx, t, f, "job-a"), f.ws.ID, "alice", newState("l2", 3, up), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("drift begin: %v", err)
	}
	_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(up))
	if !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("lineage drift: %v, want ErrWholeUnitLocked", err)
	}
	requireUnchanged(t, f, cur, pending.Version.ID)
}

// checkForcedMergeLineageDrift moves the current state to another lineage
// after the claim of job-a took its base, as checkStrictLineageDrift does, and
// then sends a forced upload of job-a. A forced upload skips the serial and
// lineage checks, so the merge commits with the next serial in the lineage of
// the current state. Without the skip, the lineage check of the base and the
// current state refuses the upload with ErrWholeUnitLocked, so this case
// fails.
func checkForcedMergeLineageDrift(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	claimedFixture(t, f)
	ctx := t.Context()
	enableForcedWrite(ctx, t, f)
	drifted := `{"version":4,"serial":2,"lineage":"l2","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}]}`
	forced := workspace.NewState{Lineage: "l2", MD5: sum(drifted), Outputs: nil, Serial: 2, Force: true}
	if err := f.push(t, forced, drifted); err != nil {
		t.Fatalf("push drifted state: %v", err)
	}
	up := `{"version":4,"serial":3,"lineage":"l2","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]}]}`
	pending, err := f.svc.BeginState(
		asLockedJob(ctx, t, f, "job-a"), f.ws.ID, "alice",
		workspace.NewState{Lineage: "l2", MD5: sum(up), Outputs: nil, Serial: 3, Force: true},
		authority(forcedOnly(), noRecord),
	)
	if err != nil {
		t.Fatalf("forced drift begin: %v", err)
	}
	got, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(up))
	if err != nil {
		t.Fatalf("forced merge after lineage drift: %v, want success", err)
	}
	if got.Serial != 3 || got.Lineage != "l2" {
		t.Fatalf("forced merge = serial %d lineage %q, want serial 3 lineage l2", got.Serial, got.Lineage)
	}
}

// forcedMerge is a forced declare of job-a under its claim, before its upload.
type forcedMerge struct {
	fix     fixture
	base    workspace.StateVersion
	pending workspace.PendingState
	content string
}

func checkCapabilityForcedMerge(t *testing.T, baseContent string) {
	t.Helper()

	fm := declareForcedMerge(t, baseContent)
	got, err := fm.fix.svc.MergeStateUpload(
		t.Context(),
		fm.pending.Version.ID,
		fm.pending.Upload,
		strings.NewReader(fm.content),
	)
	if err != nil {
		t.Fatalf("forced merge: %v, want success with the fence checked", err)
	}
	if got.Serial != fm.base.Serial+1 {
		t.Fatalf("forced serial = %d, want %d", got.Serial, fm.base.Serial+1)
	}
}

// checkForcedMergeFence lands a failover before the commit of a forced
// merge. The forced merge skips the lineage check, but not the fence.
func checkForcedMergeFence(t *testing.T, baseContent string) {
	t.Helper()

	fm := declareForcedMerge(t, baseContent)
	fm.fix.store.beforeFinalize = func(workspace.StateVersion) { failOver(fm.fix) }
	_, err := fm.fix.svc.MergeStateUpload(t.Context(), fm.pending.Version.ID, fm.pending.Upload,
		strings.NewReader(fm.content))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("forced merge with a mismatched fence: %v, want namespace.ErrFenced", err)
	}
	requireUnchanged(t, fm.fix, fm.base, fm.pending.Version.ID)
}

// checkForcedMergeLock gives the lock of the workspace to bob after the
// forced declare of alice. The forced merge skips the lineage check, but not
// the lock.
func checkForcedMergeLock(t *testing.T, baseContent string) {
	t.Helper()

	fm := declareForcedMerge(t, baseContent)
	f := fm.fix
	f.store.mu.Lock()
	w := f.store.workspaces[f.ws.ID]
	w.Lock = workspace.Lock{LockedAt: *f.now, ID: "lock-bob", Holder: "bob", Reason: "apply", TokenID: "", JobID: ""}
	f.store.workspaces[f.ws.ID] = w
	f.store.mu.Unlock()
	_, err := f.svc.MergeStateUpload(t.Context(), fm.pending.Version.ID, fm.pending.Upload,
		strings.NewReader(fm.content))
	if !errors.Is(err, workspace.ErrLockedByOther) {
		t.Fatalf("forced merge under the lock of bob: %v, want ErrLockedByOther", err)
	}
	requireUnchanged(t, f, fm.base, fm.pending.Version.ID)
}

// declareForcedMerge pushes baseContent, registers the claim of job-a on
// null_resource.a, turns the forced-write switches on and declares a forced
// version of job-a under the lock of alice.
func declareForcedMerge(t *testing.T, baseContent string) forcedMerge {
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
		asLockedJob(fctx, t, ff, "job-a"),
		ff.ws.ID,
		"alice",
		forcedNew,
		authority(forcedOnly(), noRecord),
	)
	if err != nil {
		t.Fatalf("force begin: %v", err)
	}

	return forcedMerge{fix: ff, base: fbase, pending: pendingForced, content: forcedUp}
}

func enableForcedWrite(fctx context.Context, t *testing.T, ff fixture) {
	t.Helper()

	err := ff.setNamespaceOverrides(fctx, namespace.Overrides{Forced: true, Unlocked: false})
	if err != nil {
		t.Fatalf("force namespace switch: %v", err)
	}
	_, err = ff.svc.SetOverrides(
		fctx,
		ff.ws.ID,
		namespace.Overrides{Forced: true, Unlocked: false},
		switchEntry(),
	)
	if err != nil {
		t.Fatalf("force unit switch: %v", err)
	}
}

func checkCapabilityOrphan(t *testing.T) {
	t.Helper()

	of := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	octx := t.Context()
	orphanBase := `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	base := pushPairBase(t, of, orphanBase)
	upA := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a1"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b0"}}]}]}`
	if _, err := mergeUpload(octx, t, of, mergeInput{job: "job-a", content: upA, serial: 2}); err != nil {
		t.Fatalf("orphan setup merge A: %v", err)
	}
	injectClaimB(t, of, base.ID, "null_resource.a", "null_resource.b")
	before := listStateBlobs(t, of.blobs, of.ws.ID)
	conflict := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a-conflict"}}]},{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"b2"}}]}]}`
	_, err := mergeUpload(octx, t, of, mergeInput{job: "job-b", content: conflict, serial: 2})
	if !errors.Is(err, workspace.ErrInstanceConflict) {
		t.Fatalf("orphan conflict: %v, want ErrInstanceConflict", err)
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
		asLockedJob(ctx, t, f, "job-a"),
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
	checkForcedMergeFence(t, baseContent)
	checkForcedMergeLock(t, baseContent)
	checkForcedMergeLineageDrift(t)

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
		asLockedJob(ctx, t, f, "job-a"), f.ws.ID, "alice",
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

// checkRetryOriginal retries a merged upload with its request bytes and
// expects the published version.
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

// checkRetryDenied retries a merged upload with other bytes and expects
// ErrUploadDenied. The second case has the size of the request and other
// bytes, so it fails when the comparison drops the MD5 half.
func checkRetryDenied(t *testing.T) {
	t.Helper()

	sameSize := strings.Replace(mergeRequest, `"a1"`, `"a2"`, 1)
	if len(sameSize) != len(mergeRequest) || sameSize == mergeRequest {
		t.Fatal("the same-size body must have the length and not the bytes of the request")
	}
	for _, body := range []string{mergeRequest + " ", sameSize} {
		f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
		pending, _ := mergedUpload(t, f)
		_, err := f.svc.MergeStateUpload(
			t.Context(),
			pending.Version.ID,
			pending.Upload,
			strings.NewReader(body),
		)
		if !errors.Is(err, workspace.ErrUploadDenied) {
			t.Fatalf("retry with other bytes (size %d): %v, want ErrUploadDenied", len(body), err)
		}
	}
}

// checkRetryZeroReceipt retries a version with a zero receipt with the bytes
// that match its MD5 and size, and expects ErrUploadDenied from the
// zero-receipt guard of confirmRetry. The comparison of the receipt also
// denies the retry, with another text, so the case checks the text of the
// guard: it fails when the guard is removed.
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
	if !errors.Is(err, workspace.ErrUploadDenied) || !strings.Contains(err.Error(), "upload receipt") {
		t.Fatalf("retry of a zero receipt: %v, want ErrUploadDenied from the zero-receipt guard", err)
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

// checkRetrySizeMismatch keeps the MD5 of the receipt and sets its size to
// one byte more than the request. A retry with the request bytes then
// matches the MD5 and not the size, so the case fails when the comparison
// drops the size half.
func checkRetrySizeMismatch(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	pending, merged := mergedUpload(t, f)
	f.store.mu.Lock()
	stored := f.store.versions[merged.ID]
	stored.Received.Size = int64(len(mergeRequest)) + 1
	f.store.versions[merged.ID] = stored
	f.store.mu.Unlock()
	if stored.Received.MD5 != rawSum(mergeRequest) {
		t.Fatal("the receipt must keep the MD5 of the request")
	}
	_, err := f.svc.MergeStateUpload(
		t.Context(),
		pending.Version.ID,
		pending.Upload,
		strings.NewReader(mergeRequest),
	)
	if !errors.Is(err, workspace.ErrUploadDenied) {
		t.Fatalf("retry with the MD5 and not the size of the receipt: %v, want ErrUploadDenied", err)
	}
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

// TestMergeRetry_ComparesUploadReceipt proves a retry of a finalized upload is
// compared with the receipt of the upload, never with the MD5 and size of the
// stored content.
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

	t.Run("e: a receipt with the MD5 and another size denies the request bytes", func(t *testing.T) {
		t.Parallel()

		checkRetrySizeMismatch(t)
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
		endClaimOfJobA(ctx, t, f)
	}
	declCtx := ctx
	if job != "" {
		declCtx = asLockedJob(ctx, t, f, job)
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

// endClaimOfJobA ends the claim of job-a, as the end of that job does.
func endClaimOfJobA(ctx context.Context, t *testing.T, f fixture) {
	t.Helper()

	reg, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: f.store, Versions: f.store, Deleted: f.store, Manual: nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         f.claims, Clock: nil, Now: func() time.Time { return *f.now }, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	fence := namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}
	if _, err = reg.ReleaseByJob(ctx, fence, "job-a", workspace.ClaimEndedByJob, *f.now); err != nil {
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
	endClaimOfJobA(ctx, t, f)
	if _, err := f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	registerClaim(t, f, "job-a", base.ID, "null_resource.a")
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}
	pending, err := f.svc.BeginState(
		asLockedJob(ctx, t, f, "job-a"), f.ws.ID, "alice",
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

func checkFindClaimUnlocked(t *testing.T) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	claimedFixture(t, f)
	ctx := t.Context()
	err := f.setNamespaceOverrides(ctx, namespace.Overrides{Forced: false, Unlocked: true})
	if err != nil {
		t.Fatalf("namespace switch: %v", err)
	}
	_, err = f.svc.SetOverrides(
		ctx,
		f.ws.ID,
		namespace.Overrides{Forced: false, Unlocked: true},
		switchEntry(),
	)
	if err != nil {
		t.Fatalf("unit switch: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock for unlocked write: %v", err)
	}
	pending, err := f.svc.BeginState(
		asLockedJob(ctx, t, f, "job-a"), f.ws.ID, "alice",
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
	other := claimOtherWorkspace(ctx, t, f)
	pending, err := f.svc.BeginState(
		asLockedJob(ctx, t, f, "job-foreign"), f.ws.ID, "alice",
		newState("l1", 2, mergeRequest), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	got, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	// The plain path stores the request bytes as sent: the MD5 is the MD5 of
	// the request, the serial is the declared one, and the version is current.
	if got.MD5 != rawSum(mergeRequest) || got.Received.MD5 != got.MD5 || got.Serial != 2 {
		t.Fatalf("version = MD5 %x receipt %x serial %d, want the plain upload of the request with serial 2",
			got.MD5, got.Received.MD5, got.Serial)
	}
	if body := readBody(t, f, got); body != mergeRequest {
		t.Fatalf("stored body = %q, want the request bytes, not a merge against the base of the other workspace", body)
	}
	// The claim on the other workspace gets no touch, and neither does this one.
	if touches := claimTouches(t, f, other); len(touches) != 0 {
		t.Fatalf("touches of the other workspace = %v, want none", touches)
	}
	if touches := claimTouches(t, f, f.ws.ID); len(touches) != 0 {
		t.Fatalf("touches of the workspace = %v, want none", touches)
	}
}

// claimOtherWorkspace makes a second workspace with a state, and registers a
// claim of job-foreign on it. It returns the ID of the second workspace.
func claimOtherWorkspace(ctx context.Context, t *testing.T, f fixture) workspace.ID {
	t.Helper()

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

	return other.ID
}

// claimTouches returns the recorded touches of the workspace ws in the claim
// store of f.
func claimTouches(t *testing.T, f fixture, ws workspace.ID) []workspace.ClaimTouch {
	t.Helper()

	var touches []workspace.ClaimTouch
	fence := namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}
	err := f.claims.WithClaims(t.Context(), ws, fence, func(tx workspace.ClaimTx) error {
		var listErr error
		touches, listErr = tx.Touches(t.Context())
		return listErr
	})
	if err != nil {
		t.Fatalf("touches of %s: %v", ws, err)
	}

	return touches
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
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         f.claims, Clock: nil, Now: func() time.Time { return *f.now }, Lease: 0,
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
		{
			name:    "a version with no job during the apply of job-a holds the whole-unit lock",
			job:     "",
			end:     false,
			wantErr: workspace.ErrWholeUnitLocked,
			merged:  false,
		},
		{
			name:    "a version with no job after the claim of job-a ended takes the upload path",
			job:     "",
			end:     true,
			wantErr: nil,
			merged:  false,
		},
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
		asLockedJob(ctx, t, f, "job-a"), f.ws.ID, "alice",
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
	wantReceipt := workspace.UploadReceipt{MD5: rawSum(mergeRequest), Size: int64(len(mergeRequest))}
	if first.Received != wantReceipt {
		t.Fatalf("receipt = %v, want the MD5 and size of the request %v", first.Received, wantReceipt)
	}
	stored, err := f.svc.ReadState(ctx, first.ID)
	if err != nil || stored.Received != wantReceipt {
		t.Fatalf("stored receipt = %v, %v; want %v", stored.Received, err, wantReceipt)
	}
	if first.MD5 == wantReceipt.MD5 {
		t.Fatal("version MD5 is the MD5 of the request, want the MD5 of the merged bytes")
	}

	retry, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if err != nil || retry.ID != first.ID || retry.Serial != first.Serial {
		t.Fatalf("retry = %s serial %d, %v; want %s serial %d", retry.ID, retry.Serial, err, first.ID, first.Serial)
	}
}

// declareJobA declares content as a version of job-a with the serial under
// the lock of alice.
func declareJobA(t *testing.T, f fixture, serial int64, content string) workspace.PendingState {
	t.Helper()

	pending, err := f.svc.BeginState(
		asLockedJob(t.Context(), t, f, "job-a"), f.ws.ID, "alice",
		newState("l1", serial, content), authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	return pending
}

// TestMergeStateUpload_SupersededBaseRefused proves an upload whose claim
// names a base that is no longer stored is refused with ErrBaseSuperseded and
// creates no state.
func TestMergeStateUpload_SupersededBaseRefused(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := claimedFixture(t, f)
	later := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}]}`
	if err := f.push(t, newState("l1", 2, later), later); err != nil {
		t.Fatalf("push later state: %v", err)
	}
	cur, err := f.svc.Current(t.Context(), f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	pending := declareJobA(t, f, 3, mergeRequest)
	f.store.mu.Lock()
	delete(f.store.versions, base.ID)
	f.store.mu.Unlock()

	_, err = f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if !errors.Is(err, workspace.ErrBaseSuperseded) {
		t.Fatalf("pruned base: %v, want ErrBaseSuperseded", err)
	}
	requireUnchanged(t, f, cur, pending.Version.ID)
}

// TestMergeStateUpload_EmptyUploadCreatesNothing proves an upload under a
// claim with no resource instance change, and an upload with no bytes, are
// refused and create no state version and no blob.
func TestMergeStateUpload_EmptyUploadCreatesNothing(t *testing.T) {
	t.Parallel()

	noChange := `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}]}`
	for _, content := range []string{noChange, ""} {
		f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
		base := claimedFixture(t, f)
		pending := declareJobA(t, f, 2, content)
		before := listStateBlobs(t, f.blobs, f.ws.ID)
		_, err := f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(content))
		if err == nil {
			t.Fatalf("upload %q: succeeded, want a refusal", content)
		}
		requireUnchanged(t, f, base, pending.Version.ID)
		if after := listStateBlobs(t, f.blobs, f.ws.ID); len(after) != len(before) {
			t.Fatalf("upload %q: blobs before %d, after %d, want no new blob", content, len(before), len(after))
		}
	}
}

// TestMergeStateUpload_OversizedBodyRefused proves a claim-bound upload over
// the state size limit is refused with ErrTooLarge before it is merged.
func TestMergeStateUpload_OversizedBodyRefused(t *testing.T) {
	t.Parallel()

	limit := int64(len(mergeRequest)) + 16
	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, limit)
	base := claimedFixture(t, f)
	oversized := mergeRequest + strings.Repeat(" ", 64)
	pending := declareJobA(t, f, 2, oversized)
	_, err := f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(oversized))
	if !errors.Is(err, workspace.ErrTooLarge) {
		t.Fatalf("oversized upload: %v, want ErrTooLarge", err)
	}
	requireUnchanged(t, f, base, pending.Version.ID)
}

// TestMergeStateUpload_RecordsTouches proves a merge records the addresses
// it changed as a touch of the committed version.
func TestMergeStateUpload_RecordsTouches(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	_, merged := mergedUpload(t, f)
	touches := claimTouches(t, f, f.ws.ID)
	if len(touches) != 1 || touches[0].Version != merged.ID ||
		len(touches[0].Addresses) != 1 || touches[0].Addresses[0] != "null_resource.a" {
		t.Fatalf("touches = %v, want one touch of %s on null_resource.a", touches, merged.ID)
	}
}

// TestMergeStateUpload_FailedTouchCommitsNothing proves that a touch that the store
// cannot write leaves no committed version, and that the same upload then commits
// with its one touch. That touch refuses a later claim with the old base.
func TestMergeStateUpload_FailedTouchCommitsNothing(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := claimedFixture(t, f)
	f.store.failTouch = errTouchStoreDown

	upload := func() (workspace.StateVersion, error) {
		pending := declareJobA(t, f, 2, mergeRequest)

		return f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	}

	if _, err := upload(); !errors.Is(err, errTouchStoreDown) {
		t.Fatalf("failed touch: %v, want the touch error", err)
	}

	if cur, err := f.svc.Current(t.Context(), f.ws.ID); err != nil || cur.ID != base.ID {
		t.Fatalf("current after a failed touch = %s, %v, want the base %s", cur.ID, err, base.ID)
	}

	f.store.failTouch = nil

	sv, err := upload()
	if err != nil {
		t.Fatalf("the same upload again: %v", err)
	}

	touches := claimTouches(t, f, f.ws.ID)
	if len(touches) != 1 || touches[0].Version != sv.ID ||
		!slices.Equal(touches[0].Addresses, []string{"null_resource.a"}) {
		t.Fatalf("touches = %+v, want one touch of %s on null_resource.a", touches, sv.ID)
	}
}

// TestMergeStateUpload_PlainPathMatchesUpload proves the plain path of
// MergeStateUpload and Upload give the same version for one input: both run
// the one body of Upload.
func TestMergeStateUpload_PlainPathMatchesUpload(t *testing.T) {
	t.Parallel()

	upload := func(f fixture, pending workspace.PendingState) (workspace.StateVersion, error) {
		return f.svc.Upload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(mergeBase))
	}
	merge := func(f fixture, pending workspace.PendingState) (workspace.StateVersion, error) {
		return f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(mergeBase))
	}

	var got [2]workspace.StateVersion
	var bodies [2]string
	for i, run := range []func(fixture, workspace.PendingState) (workspace.StateVersion, error){upload, merge} {
		f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
		if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "apply"); err != nil {
			t.Fatalf("lock: %v", err)
		}
		pending, err := f.svc.BeginState(
			t.Context(), f.ws.ID, "alice", newState("l1", 1, mergeBase), authority(forcedOnly(), nil),
		)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		sv, err := run(f, pending)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		got[i] = sv
		bodies[i] = readBody(t, f, sv)
	}

	a, b := got[0], got[1]
	checks := []struct {
		name string
		same bool
	}{
		{"status", a.Status == b.Status},
		{"serial", a.Serial == b.Serial},
		{"lineage", a.Lineage == b.Lineage},
		{"digest of the stored content", a.MD5 == b.MD5},
		{"size", a.Size == b.Size},
		{"receipt", a.Received == b.Received},
		{"client-encryption bit", a.ClientEncrypted == b.ClientEncrypted},
		// The outputs are sealed with a fresh nonce, so only their size compares.
		{"size of the sealed outputs", len(a.Outputs) == len(b.Outputs)},
		{"body", bodies[0] == bodies[1]},
	}
	for _, c := range checks {
		if !c.same {
			t.Errorf("the %s of the plain path differs from Upload", c.name)
		}
	}
}

// pairState is a state at serial with the instances null_resource.a and
// null_resource.b, whose ids are a and b.
func pairState(serial int, a, b string) string {
	return fmt.Sprintf(`{"version":4,"serial":%d,"lineage":"l1","outputs":{},"resources":[`+
		`{"mode":"managed","type":"null_resource","name":"a","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":%q}}]},`+
		`{"mode":"managed","type":"null_resource","name":"b","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[{"schema_version":0,"attributes":{"id":%q}}]}]}`,
		serial, a, b)
}

// armedClaimStore returns a wrap for newFixtureClaims whose ListClaims passes
// the claims through until *armed is true. From then on it gives each claim of
// job-a that a ListClaims call returns to change, as a hostile store row
// would.
func armedClaimStore(
	armed *bool, change func(c *workspace.Claim),
) func(*workspace.MemoryClaimStore) workspace.ClaimStore {
	return func(inner *workspace.MemoryClaimStore) workspace.ClaimStore {
		return &hostileClaimStore{MemoryClaimStore: inner, list: func(claims []workspace.Claim) []workspace.Claim {
			if !*armed {
				return claims
			}
			for i := range claims {
				if claims[i].JobID == "job-a" {
					change(&claims[i])
				}
			}
			return claims
		}}
	}
}

// TestMergeStateUpload_ClaimEndsBeforeCommit ends the claim of job-a after
// the service read it and before the commit transaction. The store checks the
// claim in the commit transaction, so the commit is refused with ErrClaimEnded
// and the state does not change.
func TestMergeStateUpload_ClaimEndsBeforeCommit(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := claimedFixture(t, f)
	pending := declareJobA(t, f, 2, mergeRequest)
	before := listStateBlobs(t, f.blobs, f.ws.ID)
	ctx := t.Context()
	f.store.beforeFinalize = func(workspace.StateVersion) { endClaimOfJobA(ctx, t, f) }

	_, err := f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if !errors.Is(err, workspace.ErrClaimEnded) {
		t.Fatalf("claim ended before the commit: %v, want ErrClaimEnded", err)
	}
	requireUnchanged(t, f, base, pending.Version.ID)
	if after := listStateBlobs(t, f.blobs, f.ws.ID); len(after) != len(before) {
		t.Fatalf("blobs before %d, after %d, want no new blob", len(before), len(after))
	}
}

// TestMergeStateUpload_ClaimGoneAtSecondRead gives the second read of the
// claim of job-a no claim of the job, as a claim that ended between the
// reads. The upload is refused with ErrClaimEnded and never takes the plain
// path.
func TestMergeStateUpload_ClaimGoneAtSecondRead(t *testing.T) {
	t.Parallel()

	armed := false
	calls := 0
	f := newFixtureClaims(t, mergeFixtureDeps(t), armedClaimStore(&armed, func(c *workspace.Claim) {
		calls++
		// The first read is the lookup. Each later read, the check of the
		// wrapper lock and the second read of the claim, finds no claim of job-a.
		if calls > 1 {
			c.JobID = "job-gone"
		}
	}))
	base := claimedFixture(t, f)
	pending := declareJobA(t, f, 2, mergeRequest)
	armed = true

	_, err := f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if !errors.Is(err, workspace.ErrClaimEnded) {
		t.Fatalf("claim gone at the second read: %v, want ErrClaimEnded", err)
	}
	requireUnchanged(t, f, base, pending.Version.ID)
}

// TestMergeStateUpload_ClaimOfAnotherWorkspaceNotUsed gives the lookup a claim
// of job-a that names another workspace, as a hostile store row would. The
// lookup skips the row, so the version takes the plain upload path: the
// stored bytes are the request bytes and no merge runs. Without the workspace
// check of the lookup, the claim reaches newClaimMerge and the upload is
// refused with ErrClaimNotFound, so this test fails.
func TestMergeStateUpload_ClaimOfAnotherWorkspaceNotUsed(t *testing.T) {
	t.Parallel()

	armed := false
	f := newFixtureClaims(t, mergeFixtureDeps(t), armedClaimStore(&armed, func(c *workspace.Claim) {
		c.WorkspaceID = "ws-other"
	}))
	claimedFixture(t, f)
	pending := declareJobA(t, f, 2, mergeRequest)
	armed = true

	got, err := f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if err != nil {
		t.Fatalf("claim of another workspace: %v, want the plain upload path", err)
	}
	if got.MD5 != rawSum(mergeRequest) || got.Received.MD5 != got.MD5 || got.Serial != 2 {
		t.Fatalf("version = MD5 %x receipt %x serial %d, want the plain upload of the request with serial 2",
			got.MD5, got.Received.MD5, got.Serial)
	}
	if body := readBody(t, f, got); body != mergeRequest {
		t.Fatalf("stored body = %q, want the request bytes", body)
	}
	if touches := claimTouches(t, f, f.ws.ID); len(touches) != 0 {
		t.Fatalf("touches = %v, want none", touches)
	}
}

// TestMergeStateUpload_WithoutRegistryRefused merges the upload of job-a on a
// service that has a claim store but no claim registry. The registry check of
// the commit refuses the merge with ErrMissingDependency: the state does not
// change and no merged blob remains.
func TestMergeStateUpload_WithoutRegistryRefused(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := claimedFixture(t, f)
	pending := declareJobA(t, f, 2, mergeRequest)
	before := listStateBlobs(t, f.blobs, f.ws.ID)
	workspace.DropClaimRegistryForTest(f.svc)

	_, err := f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if !errors.Is(err, workspace.ErrMissingDependency) {
		t.Fatalf("merge without a claim registry: %v, want ErrMissingDependency", err)
	}
	requireUnchanged(t, f, base, pending.Version.ID)
	if after := listStateBlobs(t, f.blobs, f.ws.ID); len(after) != len(before) {
		t.Fatalf("blobs before %d, after %d, want no new blob", len(before), len(after))
	}
}

// TestMergeStateUpload_ChecksumMismatchRefused declares the request of job-a
// and sends other bytes whose MD5 is not the declared MD5. The request check
// refuses them with ErrChecksumMismatch, and no version is finalized.
func TestMergeStateUpload_ChecksumMismatchRefused(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := claimedFixture(t, f)
	pending := declareJobA(t, f, 2, mergeRequest)
	before := listStateBlobs(t, f.blobs, f.ws.ID)
	other := strings.Replace(mergeRequest, `"a1"`, `"a2"`, 1)

	_, err := f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(other))
	if !errors.Is(err, workspace.ErrChecksumMismatch) {
		t.Fatalf("upload with another MD5: %v, want ErrChecksumMismatch", err)
	}
	requireUnchanged(t, f, base, pending.Version.ID)
	if after := listStateBlobs(t, f.blobs, f.ws.ID); len(after) != len(before) {
		t.Fatalf("blobs before %d, after %d, want no new blob", len(before), len(after))
	}
}

// TestMergeStateUpload_OutsideClaimRefused sends an upload of job-a, whose
// claim holds null_resource.a, that also adds null_resource.b. The upload is
// rejected and the state does not change.
func TestMergeStateUpload_OutsideClaimRefused(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := claimedFixture(t, f)
	outside := pairState(2, "a1", "b-new")
	pending := declareJobA(t, f, 2, outside)

	_, err := f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(outside))
	if err == nil || !strings.Contains(err.Error(), "outside its claim") {
		t.Fatalf("upload outside the claim: %v, want the outside-claim refusal", err)
	}
	requireUnchanged(t, f, base, pending.Version.ID)
}

// TestMergeStateUpload_SupersededBaseKeptRefused keeps the base of the claim
// of job-a on null_resource.a and null_resource.b, and commits a later state
// that changes null_resource.b. The upload of job-a changes only
// null_resource.a, so it is not an instance conflict, but its base is
// superseded for its set: it is refused with ErrBaseSuperseded and creates no
// state version.
func TestMergeStateUpload_SupersededBaseKeptRefused(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	baseContent := pairState(1, "a0", "b0")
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
	registerClaim(t, f, "job-a", base.ID, "null_resource.a", "null_resource.b")
	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}
	later := pairState(2, "a0", "b-later")
	if err = f.push(t, newState("l1", 2, later), later); err != nil {
		t.Fatalf("push later state: %v", err)
	}
	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}

	up := pairState(3, "a1", "b0")
	pending := declareJobA(t, f, 3, up)
	_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(up))
	if !errors.Is(err, workspace.ErrBaseSuperseded) {
		t.Fatalf("superseded base: %v, want ErrBaseSuperseded", err)
	}
	requireUnchanged(t, f, cur, pending.Version.ID)
}

// TestStrictCase_SameEnvelopeRefused proves the encrypted envelope check on its
// own. The base, the current state and the upload carry the same envelope and
// differ only in the serial, which the top-level comparison skips, so only the
// envelope check can refuse the upload with ErrWholeUnitLocked.
func TestStrictCase_SameEnvelopeRefused(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	baseContent := `{"serial":1,"lineage":"l1","meta":{},"encrypted_data":"x","encryption_version":"v0"}`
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

	up := `{"serial":2,"lineage":"l1","meta":{},"encrypted_data":"x","encryption_version":"v0"}`
	_, err = mergeUpload(ctx, t, f, mergeInput{job: "job-a", content: up, serial: 2})
	if !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("same envelope: %v, want ErrWholeUnitLocked", err)
	}
}

// TestMergeStateUpload_BaseRowSerialMismatchRefused plants a hostile row: the
// stored base version names serial 7, and its stored document says serial 1.
// The merge compares the serial of the document with the serial of the row, so
// it is refused with ErrBaseSuperseded and creates no state version. This is
// the test of the serial check on its own: the claim, the base ID and the
// fence are valid.
func TestMergeStateUpload_BaseRowSerialMismatchRefused(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()
	baseContent := pairState(1, "a0", "b0")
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
	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}

	// The client serial is higher than the hostile serial, so the check of the
	// client serial does not refuse the upload first.
	up := pairState(8, "a1", "b0")
	pending := declareJobA(t, f, 8, up)

	f.store.mu.Lock()
	hostile := f.store.versions[base.ID]
	hostile.Serial = 7
	f.store.versions[base.ID] = hostile
	f.store.mu.Unlock()

	_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(up))
	if !errors.Is(err, workspace.ErrBaseSuperseded) {
		t.Fatalf("base row serial differs from its document: %v, want ErrBaseSuperseded", err)
	}

	f.store.mu.Lock()
	stored := f.store.versions[pending.Version.ID]
	f.store.mu.Unlock()
	if stored.Status != workspace.StatusPending {
		t.Fatalf("version %s status = %v, want pending", pending.Version.ID, stored.Status)
	}
}

// TestMergeStateUpload_DeadWrapperLockExpires holds the whole-unit lock with
// an accepted claim of the local wrapper, whose holder then dies without a
// release. A merge of job-a waits with ErrWholeUnitLocked. After the lease of
// the wrapper claim, the expiry of the server ends the claim, and the next
// merge of job-a goes on.
func TestMergeStateUpload_DeadWrapperLockExpires(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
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
	registerWrapperClaim(ctx, t, f, base.ID)
	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}

	waiting := declareJobA(t, f, 2, mergeRequest)
	_, err = f.svc.MergeStateUpload(ctx, waiting.Version.ID, waiting.Upload, strings.NewReader(mergeRequest))
	if !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("merge under the wrapper lock: %v, want ErrWholeUnitLocked", err)
	}

	*f.now = f.now.Add(workspace.ClaimLease + time.Minute)
	fence := namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}
	ended, err := f.claims.ExpireClaims(ctx, fence, *f.now, 10)
	if err != nil || ended != 1 {
		t.Fatalf("expire claims = %d, %v; want the wrapper claim ended", ended, err)
	}

	next := declareJobA(t, f, 2, mergeRequest)
	got, err := f.svc.MergeStateUpload(ctx, next.Version.ID, next.Upload, strings.NewReader(mergeRequest))
	if err != nil {
		t.Fatalf("merge after the lease of the dead holder: %v", err)
	}
	if got.Serial != base.Serial+1 || got.MD5 == got.Received.MD5 {
		t.Fatalf("version = serial %d, merged %v; want the merge at serial %d",
			got.Serial, got.MD5 != got.Received.MD5, base.Serial+1)
	}
}

// guardedMerge is a claim, a base and a version that pass each guard of
// newClaimMerge. Each case of TestNewClaimMerge_RefusesHostileRow changes one
// field, so only one guard can refuse it.
type guardedMerge struct {
	claim workspace.Claim
	base  workspace.StateVersion
	sv    workspace.StateVersion
}

func validGuardedMerge(now time.Time) guardedMerge {
	var g guardedMerge

	g.claim.ID = "clm-1"
	g.claim.WorkspaceID = "ws-1"
	g.claim.Base = "sv-base"
	g.claim.JobID = "job-1"
	g.claim.State = workspace.ClaimAccepted
	g.claim.LeaseEndsAt = now.Add(time.Hour)

	g.base.ID = "sv-base"
	g.base.Workspace = "ws-1"
	g.base.Status = workspace.StatusFinalized
	g.base.Serial = 4

	g.sv.ID = "sv-new"
	g.sv.Workspace = "ws-1"
	g.sv.Origin = identity.StateOrigin{Job: "job-1", Commit: ""}

	return g
}

// TestNewClaimMerge_RefusesHostileRow sends a hostile claim or base directly to
// newClaimMerge, as if claimForJob had not skipped it, so each guard must refuse
// it alone.
func TestNewClaimMerge_RefusesHostileRow(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name   string
		change func(g *guardedMerge)
		want   error
	}{
		{
			name:   "claim of another workspace",
			change: func(g *guardedMerge) { g.claim.WorkspaceID = "ws-2" },
			want:   workspace.ErrClaimNotFound,
		},
		{
			name:   "claim of another job",
			change: func(g *guardedMerge) { g.claim.JobID = "job-2" },
			want:   workspace.ErrClaimNotFound,
		},
		{
			name: "version with no job and a wrapper claim",
			change: func(g *guardedMerge) {
				g.claim.JobID = ""
				g.sv.Origin.Job = ""
			},
			want: workspace.ErrClaimNotFound,
		},
		{
			name:   "ended claim",
			change: func(g *guardedMerge) { g.claim.State = workspace.ClaimEnded },
			want:   workspace.ErrClaimEnded,
		},
		{
			name:   "accepted claim with an ended lease",
			change: func(g *guardedMerge) { g.claim.LeaseEndsAt = now },
			want:   workspace.ErrClaimEnded,
		},
		{
			name:   "refused claim",
			change: func(g *guardedMerge) { g.claim.State = workspace.ClaimRefused },
			want:   workspace.ErrClaimNotFound,
		},
		{
			name:   "base other than the claim base",
			change: func(g *guardedMerge) { g.base.ID = "sv-other" },
			want:   workspace.ErrBaseSuperseded,
		},
		{
			name:   "base of another workspace",
			change: func(g *guardedMerge) { g.base.Workspace = "ws-2" },
			want:   workspace.ErrBaseSuperseded,
		},
		{
			name:   "base not finalized",
			change: func(g *guardedMerge) { g.base.Status = workspace.StatusPending },
			want:   workspace.ErrBaseSuperseded,
		},
	}

	valid := validGuardedMerge(now)
	if err := workspace.NewClaimMergeForTest(valid.claim, valid.base, valid.sv, now); err != nil {
		t.Fatalf("valid row: %v, want no error", err)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := validGuardedMerge(now)
			tc.change(&g)

			err := workspace.NewClaimMergeForTest(g.claim, g.base, g.sv, now)
			if !errors.Is(err, tc.want) {
				t.Fatalf("newClaimMerge = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestReadStateForClaim_HostileBase sends hostile claim rows and base rows
// straight to the claim-base read, as if claim registration had not checked
// the base. Each case must serve no version and return ErrBaseSuperseded. The
// cases fail when the workspace and status check of ReadStateForClaim is
// removed.
func TestReadStateForClaim_HostileBase(t *testing.T) {
	t.Parallel()

	for _, tc := range []hostileBaseCase{
		{
			name:     "base of another workspace",
			claimRow: func(c *workspace.Claim, foreign workspace.StateVersionID) { c.Base = foreign },
			baseRow:  nil,
		},
		{
			name:     "base not finalized",
			claimRow: nil,
			baseRow:  func(sv *workspace.StateVersion) { sv.Status = workspace.StatusPending },
		},
		{
			name:     "claim row of another workspace",
			claimRow: func(c *workspace.Claim, _ workspace.StateVersionID) { c.WorkspaceID = "ws-other" },
			baseRow:  nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkHostileBase(t, tc)
		})
	}
}

// hostileBaseCase is one case of TestReadStateForClaim_HostileBase.
type hostileBaseCase struct {
	name string
	// claimRow changes the claim row of job-a that the claim store lists.
	// foreign is a finalized version of a second workspace.
	claimRow func(c *workspace.Claim, foreign workspace.StateVersionID)
	// baseRow changes the stored base version.
	baseRow func(sv *workspace.StateVersion)
}

// hostileClaimRows returns a claim store wrap that changes the claim row of
// job-a with change, when change is set.
func hostileClaimRows(
	change func(*workspace.Claim, workspace.StateVersionID), foreign *workspace.StateVersionID,
) func(*workspace.MemoryClaimStore) workspace.ClaimStore {
	return func(inner *workspace.MemoryClaimStore) workspace.ClaimStore {
		return &hostileClaimStore{MemoryClaimStore: inner, list: func(claims []workspace.Claim) []workspace.Claim {
			for i := range claims {
				if claims[i].JobID == "job-a" && change != nil {
					change(&claims[i], *foreign)
				}
			}
			return claims
		}}
	}
}

// checkHostileBase plants the hostile rows of tc and checks that the claim
// read serves no version and returns ErrBaseSuperseded.
func checkHostileBase(t *testing.T, tc hostileBaseCase) {
	t.Helper()

	foreign := new(workspace.StateVersionID)
	f := newFixtureClaims(t, mergeFixtureDeps(t), hostileClaimRows(tc.claimRow, foreign))
	*foreign = foreignBase(t, f)
	base := claimedFixture(t, f)
	if tc.baseRow != nil {
		f.store.mu.Lock()
		row := f.store.versions[base.ID]
		tc.baseRow(&row)
		f.store.versions[base.ID] = row
		f.store.mu.Unlock()
	}

	got, err := f.svc.ReadStateForClaim(t.Context(), f.ws.ID, "job-a")
	if !errors.Is(err, workspace.ErrBaseSuperseded) {
		t.Fatalf("ReadStateForClaim = %s, %v; want ErrBaseSuperseded", got.ID, err)
	}
	if got.ID != "" {
		t.Fatalf("ReadStateForClaim served version %s", got.ID)
	}
}

// foreignBase makes a second workspace in the namespace of f, pushes one
// state version to it and returns the ID of that finalized version.
func foreignBase(t *testing.T, f fixture) workspace.StateVersionID {
	t.Helper()

	ctx := t.Context()
	name, err := workspace.ParseName("other-workspace")
	if err != nil {
		t.Fatalf("name: %v", err)
	}
	other, err := f.svc.Create(ctx, workspace.Ref{Namespace: "acme", Name: name}, memPlacement("acme"))
	if err != nil {
		t.Fatalf("create other workspace: %v", err)
	}
	g := f
	g.ws = other
	if _, err = f.svc.Lock(ctx, other.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock other: %v", err)
	}
	if err = g.push(t, newState("l9", 1, mergeBase), mergeBase); err != nil {
		t.Fatalf("push other: %v", err)
	}
	if _, err = f.svc.Unlock(ctx, other.ID, "alice"); err != nil {
		t.Fatalf("unlock other: %v", err)
	}
	sv, err := f.svc.Current(ctx, other.ID)
	if err != nil {
		t.Fatalf("current other: %v", err)
	}

	return sv.ID
}

// TestAJobThatEndsDuringTheBodyMergesNoState ends the job of a claim while the body
// of its upload arrives. The merge path reads the job after the body, so the state
// stays the one before.
func TestAJobThatEndsDuringTheBodyMergesNoState(t *testing.T) {
	t.Parallel()

	const claimJob = "job-a"

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	base := claimedFixture(t, f)
	jobs := jobwritestest.Jobs[workspace.ID]{
		{ID: claimJob, Holds: f.ws.ID, PassedApply: true, Ended: false, Canceling: false, StepRuns: false},
	}

	cfg := configWithJobs(t, f, f.blobs, jobs)
	cfg.MaxStateBytes = 1 << 20

	svc, err := workspace.NewServiceWithClaims(cfg, f.claims)
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	pending, err := svc.BeginState(asLockedJob(t.Context(), t, f, claimJob), f.ws.ID, "alice",
		newState("l1", 2, mergeRequest), authority(forcedOnly(), nil))
	if err != nil {
		t.Fatalf("declare: %v", err)
	}

	// The upload URL names no job.
	_, err = svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload,
		endingBody{Reader: strings.NewReader(mergeRequest), jobs: jobs})
	if !errors.Is(err, workspace.ErrJobWrite) {
		t.Fatalf("merge = %v, want ErrJobWrite", err)
	}

	if got, curErr := svc.Current(t.Context(), f.ws.ID); curErr != nil || got.ID != base.ID {
		t.Fatalf("current = %s, %v, want %s", got.ID, curErr, base.ID)
	}

	jobs[0].Ended = false

	_, err = svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(mergeRequest))
	if err != nil {
		t.Fatalf("merge of a job that runs: %v", err)
	}
}
