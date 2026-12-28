package workspace_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// claimWorkspaces is a ClaimWorkspaces fake: the workspaces it holds, or
// an injected lookup error.
type claimWorkspaces struct {
	mu     sync.Mutex
	spaces map[workspace.ID]workspace.Workspace
	err    error
}

func (f *claimWorkspaces) GetWorkspaceByID(
	_ context.Context, id workspace.ID,
) (workspace.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.err != nil {
		return workspace.Workspace{}, f.err
	}

	w, ok := f.spaces[id]
	if !ok {
		return workspace.Workspace{}, workspace.ErrNotFound
	}

	return w, nil
}

// claimVersions is a ClaimVersions fake: the versions it holds by
// namespace, workspace and ID.
type claimVersions struct {
	mu       sync.Mutex
	versions map[versionKey]workspace.StateVersion
}

type versionKey struct {
	ns namespace.Name
	ws workspace.ID
	id workspace.StateVersionID
}

func (f *claimVersions) GetWorkspaceStateVersion(
	_ context.Context, ns namespace.Name, ws workspace.ID, id workspace.StateVersionID,
) (workspace.StateVersion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	sv, ok := f.versions[versionKey{ns: ns, ws: ws, id: id}]
	if !ok {
		return workspace.StateVersion{}, workspace.ErrStateVersionNotFound
	}

	return sv, nil
}

// claimDeleted is a ClaimDeleted fake: the IDs it reports as deleted.
type claimDeleted struct {
	deleted map[workspace.ID]bool
}

func (f *claimDeleted) DeletedWorkspace(_ context.Context, id workspace.ID) (workspace.Workspace, bool, error) {
	var gone workspace.Workspace

	gone.ID = id

	return gone, f.deleted[id], nil
}

// claimFixture holds one live workspace and one base version.
type claimFixture struct {
	workspaces *claimWorkspaces
	versions   *claimVersions
	deleted    *claimDeleted
	ws         workspace.ID
	base       workspace.StateVersionID
	fence      namespace.Fence
	ns         namespace.Name
	store      *workspace.MemoryClaimStore
}

// newClaimFixture returns a fixture with workspace ws-1 in namespace acme
// and base version sv-1.
func newClaimFixture() *claimFixture {
	ns, err := namespace.ParseName("acme")
	if err != nil {
		panic(err)
	}

	wsID := workspace.ID("ws-1")
	now := time.UnixMilli(1_700_000_000_000).UTC()
	w := workspace.Workspace{
		ID:           wsID,
		NamespaceID:  namespace.ID("ns-acme"),
		CreatedAt:    now,
		UpdatedAt:    now,
		Lock:         workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""},
		LastRelease:  workspace.NoRelease(),
		InCollection: false,
		Overrides:    namespace.Overrides{Forced: false, Unlocked: false},
		Origin:       identity.StateOrigin{Job: "", Commit: ""},
		Ref: workspace.Ref{
			Namespace: ns,
			Name:      workspace.Name("network"),
		},
		Revision: 1,
	}
	base := workspace.StateVersionID("sv-1")

	return &claimFixture{
		workspaces: &claimWorkspaces{
			mu:     sync.Mutex{},
			spaces: map[workspace.ID]workspace.Workspace{wsID: w},
			err:    nil,
		},
		versions: &claimVersions{
			mu: sync.Mutex{},
			versions: map[versionKey]workspace.StateVersion{
				{ns: ns, ws: wsID, id: base}: fixtureBaseVersion(base, wsID),
			},
		},
		deleted: &claimDeleted{deleted: map[workspace.ID]bool{}},
		ws:      wsID,
		base:    base,
		fence:   namespace.Fence{Namespace: ns, FailoverVersion: 1},
		ns:      ns,
		store:   nil,
	}
}

// fixtureBaseFinalizedAt returns the finalize time of the base version of the
// fixture.
func fixtureBaseFinalizedAt() time.Time {
	return time.UnixMilli(1_700_000_000_000).UTC()
}

// fixtureBaseVersion returns a finalized base state version with every
// field set explicitly.
func fixtureBaseVersion(base workspace.StateVersionID, wsID workspace.ID) workspace.StateVersion {
	return workspace.StateVersion{
		CreatedAt:       time.Time{},
		FinalizedAt:     fixtureBaseFinalizedAt(),
		UploadExpiresAt: time.Time{},
		Upload:          token.Digest{},
		Holder:          "",
		LockID:          "",
		ID:              base,
		Workspace:       wsID,
		Lineage:         "",
		Status:          workspace.StatusFinalized,
		Content:         "",
		Outputs:         nil,
		MD5:             [16]byte{},
		Serial:          0,
		Size:            0,
		Force:           false,
		UnlockedWrite:   false,
		Sealed:          false,
		ClientEncrypted: workspace.ClientEncryptedUnknown,
		SensitiveMarks:  nil,
		RestoredFrom:    "",
		FenceBy:         "",
		Origin:          identity.StateOrigin{Job: "", Commit: ""},
		Received:        workspace.UploadReceipt{MD5: [16]byte{}, Size: 0},
	}
}

// registry returns a ClaimRegistry over the fixture with a fixed clock. The
// registry keeps its claims in the fixture store.
func (f *claimFixture) registry() *workspace.ClaimRegistry {
	now := time.UnixMilli(1_700_000_000_000).UTC()

	f.store = workspace.NewMemoryClaimStore(f.workspaces)

	r, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces:    f.workspaces,
		Versions:      f.versions,
		Deleted:       f.deleted,
		Manual:        nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         f.store,
		Now:           func() time.Time { return now },
		Lease:         0,
	})
	if err != nil {
		panic(err)
	}

	return r
}

// claimAudit returns a valid audit entry of a claim accept in namespace
// acme. The registry sets its time, object ID and job ID.
func claimAudit() audit.Entry {
	ns, err := namespace.ParseName("acme")
	if err != nil {
		panic(err)
	}

	return audit.Entry{
		At: time.UnixMilli(1_700_000_000_000).UTC(), Namespace: ns, Subject: "ada", IDPSubject: "", TokenID: "",
		Action: "unit:claim-register", Object: "unit:network", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// list returns the claims of the fixture workspace and fails the test on a
// store error.
func (f *claimFixture) list(t *testing.T, r *workspace.ClaimRegistry) []workspace.Claim {
	t.Helper()

	got, err := r.List(t.Context(), f.ws)
	if err != nil {
		t.Fatalf("list: %v", err)
	}

	return got
}

// noteCommitted stores a later version on the fixture workspace, finalized a
// minute after the base, and records its touch of the addresses.
func (f *claimFixture) noteCommitted(
	t *testing.T, r *workspace.ClaimRegistry, id workspace.StateVersionID, addresses ...string,
) {
	t.Helper()

	later := f.addVersion(id, fixtureBaseFinalizedAt().Add(time.Minute))

	if err := r.NoteCommitted(t.Context(), f.fence, &later, addresses); err != nil {
		t.Fatalf("note committed: %v", err)
	}
}

// addVersion stores a finalized version id of the fixture workspace, finalized
// at, and returns it.
func (f *claimFixture) addVersion(id workspace.StateVersionID, at time.Time) workspace.StateVersion {
	sv := fixtureBaseVersion(id, f.ws)
	sv.FinalizedAt = at

	f.versions.mu.Lock()
	defer f.versions.mu.Unlock()

	f.versions.versions[versionKey{ns: f.ns, ws: f.ws, id: id}] = sv

	return sv
}

// register registers one claim of the fixture workspace and fails the test
// on any unexpected error.
func (f *claimFixture) register(
	t *testing.T, r *workspace.ClaimRegistry, job string, addresses ...string,
) workspace.Claim {
	t.Helper()

	claim, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false,
		Audit:       claimAudit(),
		WorkspaceID: f.ws,
		Base:        f.base,
		Addresses:   addresses,
		Principal:   "ada",
		JobID:       job,
		Replace:     false,
		Trigger:     "",
	}, f.fence)
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	return claim
}

// TestClaimSecondDisjointAccepted proves that the server stores a second
// non-replace claim as accepted when its address set shares no address
// with each accepted claim, and keeps the first accepted.
func TestClaimSecondDisjointAccepted(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	first := f.register(t, r, "job-1", "aws_instance.a")
	second := f.register(t, r, "job-2", "aws_instance.b")

	if second.State != workspace.ClaimAccepted {
		t.Fatalf("second claim state = %q, want accepted", second.State)
	}

	if first.ID == second.ID {
		t.Fatalf("second claim ID = %q, want a new ID", second.ID)
	}

	if second.StartedAt.IsZero() || second.Principal != "ada" {
		t.Fatalf("second claim = %+v, want start time and principal", second)
	}

	got := f.list(t, r)
	if len(got) != 2 || got[0].ID != first.ID || got[1].ID != second.ID {
		t.Fatalf("list = %v, want both claims in accept order", got)
	}
}

// TestClaimOverlapRefused proves that a claim that shares an address with
// an accepted claim fails with 409, names the blocking claim ID, and
// stores no claim.
func TestClaimOverlapRefused(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	first := f.register(t, r, "job-1", "aws_instance.a", "aws_instance.b")

	_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false,
		Audit:       claimAudit(),
		WorkspaceID: f.ws,
		Base:        f.base,
		Addresses:   []string{"aws_instance.b", "aws_instance.c"},
		Principal:   "ada",
		JobID:       "job-2",
		Replace:     false,
		Trigger:     "",
	}, f.fence)

	overlap, _ := errors.AsType[*workspace.OverlapError](err)
	if overlap == nil {
		t.Fatalf("register overlap = %v, want an overlap error", err)
	}

	if !errors.Is(err, workspace.ErrClaimOverlap) {
		t.Fatalf("register overlap = %v, want ErrClaimOverlap", err)
	}

	if overlap.Blocker != first.ID {
		t.Fatalf("blocker = %q, want %q", overlap.Blocker, first.ID)
	}

	if got := f.list(t, r); len(got) != 2 || got[1].State != workspace.ClaimRefused {
		t.Fatalf("list = %v, want the accepted claim and the refused claim", got)
	}
}

// TestClaimEmptySetRejected proves that a claim with an empty resource set
// fails with 422 and stores no claim.
func TestClaimEmptySetRejected(t *testing.T) {
	t.Parallel()

	for _, addresses := range [][]string{nil, {}, {"  "}, {"", "  "}} {
		f := newClaimFixture()
		r := f.registry()

		_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
			ViaJobToken: false,
			Audit:       claimAudit(),
			WorkspaceID: f.ws,
			Base:        f.base,
			Addresses:   addresses,
			Principal:   "ada",
			JobID:       "job-1",
			Replace:     false,
			Trigger:     "",
		}, f.fence)

		if !errors.Is(err, workspace.ErrClaimEmptySet) {
			t.Fatalf("register %q = %v, want ErrClaimEmptySet", addresses, err)
		}

		if got := f.list(t, r); len(got) != 0 {
			t.Fatalf("list holds %d claims, want none", len(got))
		}
	}
}

// TestClaimTouchedBaseRejected proves that a claim whose base is stale, a
// later version touched an address of the claim after its base, fails with
// 422, names the touching version, and stores no claim.
func TestClaimTouchedBaseRejected(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()
	f.noteCommitted(t, r, "sv-2", "aws_instance.a")

	_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false,
		Audit:       claimAudit(),
		WorkspaceID: f.ws,
		Base:        f.base,
		Addresses:   []string{"aws_instance.a"},
		Principal:   "ada",
		JobID:       "job-1",
		Replace:     false,
		Trigger:     "",
	}, f.fence)

	touched, _ := errors.AsType[*workspace.TouchedBaseError](err)
	if touched == nil {
		t.Fatalf("register touched base = %v, want a touched-base error", err)
	}

	if !errors.Is(err, workspace.ErrClaimTouchedBase) {
		t.Fatalf("register touched base = %v, want ErrClaimTouchedBase", err)
	}

	if touched.Version != "sv-2" {
		t.Fatalf("touching version = %q, want sv-2", touched.Version)
	}

	if got := f.list(t, r); len(got) != 0 {
		t.Fatalf("list holds %d claims, want none", len(got))
	}
}

// TestClaimUntouchedOlderBaseAccepted proves that a claim on an older base
// is accepted when no later version touched an address of its disjoint
// set.
func TestClaimUntouchedOlderBaseAccepted(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()
	f.noteCommitted(t, r, "sv-2", "aws_instance.other")

	claim := f.register(t, r, "job-1", "aws_instance.a")

	if claim.State != workspace.ClaimAccepted || claim.Base != f.base {
		t.Fatalf("claim = %+v, want accepted on the older base", claim)
	}
}

// TestClaimReplaceRefused proves that a claim that holds a replace action
// fails with 409: the closure test cannot prove the replacement disjoint,
// and an unproven closure is a conflict. The server stores no claim.
func TestClaimReplaceRefused(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false,
		Audit:       claimAudit(),
		WorkspaceID: f.ws,
		Base:        f.base,
		Addresses:   []string{"aws_instance.a"},
		Replace:     true,
		Principal:   "ada",
		JobID:       "job-1",
		Trigger:     "",
	}, f.fence)

	if !errors.Is(err, workspace.ErrClaimReplace) {
		t.Fatalf("register replace = %v, want ErrClaimReplace", err)
	}

	if got := f.list(t, r); len(got) != 0 {
		t.Fatalf("list holds %d claims, want none", len(got))
	}
}

// TestClaimSameJobRetryIdempotent proves that the same job with the same
// base and the same normalized set gets the same claim ID with no second
// record, and that a different set is a new claim.
func TestClaimSameJobRetryIdempotent(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	first := f.register(t, r, "job-1", "aws_instance.b", "aws_instance.a")
	retry := f.register(t, r, "job-1", "aws_instance.a", "aws_instance.b")

	if retry.ID != first.ID {
		t.Fatalf("retry ID = %q, want %q", retry.ID, first.ID)
	}

	if got := f.list(t, r); len(got) != 1 {
		t.Fatalf("list holds %d claims, want 1", len(got))
	}

	other := f.register(t, r, "job-1", "aws_instance.c")

	if other.ID == first.ID {
		t.Fatalf("different set ID = %q, want a new claim ID", other.ID)
	}

	if got := f.list(t, r); len(got) != 2 {
		t.Fatalf("list holds %d claims, want 2", len(got))
	}
}

// TestClaimWrapperRetryIsPerPrincipal proves that the local wrapper, which
// registers with no job ID, never gets the claim of another person: after
// the first claim ends, the same base and the same set from another
// principal is a new claim, while a retry from the same principal keeps
// the same claim ID.
func TestClaimWrapperRetryIsPerPrincipal(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	registerAs := func(principal string) workspace.Claim {
		t.Helper()

		claim, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
			ViaJobToken: false,
			Audit:       claimAudit(),
			WorkspaceID: f.ws,
			Base:        f.base,
			Addresses:   []string{"aws_instance.a"},
			Principal:   principal,
			JobID:       "",
			Replace:     false,
			Trigger:     "",
		}, f.fence)
		if err != nil {
			t.Fatalf("register as %s: %v", principal, err)
		}

		return claim
	}

	first := registerAs("ada")
	retry := registerAs("ada")

	if retry.ID != first.ID {
		t.Fatalf("retry ID = %q, want %q", retry.ID, first.ID)
	}

	expireAt := first.LeaseEndsAt.Add(time.Second)

	n, err := f.store.ExpireClaims(t.Context(), f.fence, expireAt, 10)
	if err != nil || n != 1 {
		t.Fatalf("expired claims = %d, %v, want 1", n, err)
	}

	other := registerAs("bob")

	if other.ID == first.ID {
		t.Fatalf("other principal ID = %q, want a new claim ID", other.ID)
	}

	if other.State != workspace.ClaimAccepted || other.Principal != "bob" {
		t.Fatalf("other claim = %+v, want accepted with principal bob", other)
	}

	if got := f.list(t, r); len(got) != 2 {
		t.Fatalf("list holds %d claims, want 2", len(got))
	}
}

// TestClaimAcceptAuditEntry proves that the server writes one audit entry
// with the claim ID and the job ID when it accepts a claim, and that an
// invalid audit entry rolls the accept back.
func TestClaimAcceptAuditEntry(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()
	claim := f.register(t, r, "job-1", "aws_instance.a")

	entries := f.store.Entries()
	if len(entries) != 1 || entries[0].ObjectID != claim.ID || entries[0].JobID != "job-1" {
		t.Fatalf("audit entries = %+v, want one entry with the claim and job IDs", entries)
	}

	if !entries[0].At.Equal(claim.StartedAt) {
		t.Fatalf("audit entry time = %v, want %v", entries[0].At, claim.StartedAt)
	}

	failing := newClaimFixture()
	fr := failing.registry()

	var invalid audit.Entry

	_, err := fr.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false,
		Audit:       invalid,
		WorkspaceID: failing.ws,
		Base:        failing.base,
		Addresses:   []string{"aws_instance.a"},
		Principal:   "ada",
		JobID:       "job-1",
		Replace:     false,
		Trigger:     "",
	}, failing.fence)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("register with invalid audit entry = %v, want audit.ErrInvalidEntry", err)
	}

	if got := failing.list(t, fr); len(got) != 0 {
		t.Fatalf("list holds %d claims, want none after the audit failure", len(got))
	}
}

// TestClaimBadWorkspaceOrBase proves that a claim on a missing workspace
// fails with 404, on a deleted workspace with 410, on a locked workspace
// with 422, and with an unknown base version with 422. The server stores
// no claim.
func TestClaimBadWorkspaceOrBase(t *testing.T) {
	t.Parallel()

	t.Run("missing workspace", func(t *testing.T) {
		t.Parallel()

		f := newClaimFixture()
		r := f.registry()

		_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
			ViaJobToken: false,
			Audit:       claimAudit(),
			WorkspaceID: "ws-missing",
			Base:        f.base,
			Addresses:   []string{"aws_instance.a"},
			Principal:   "ada",
			JobID:       "job-1",
			Replace:     false,
			Trigger:     "",
		}, f.fence)

		if !errors.Is(err, workspace.ErrClaimNotFound) {
			t.Fatalf("register missing workspace = %v, want ErrClaimNotFound", err)
		}
	})

	t.Run("deleted workspace", func(t *testing.T) {
		t.Parallel()

		f := newClaimFixture()
		f.deleted.deleted[f.ws] = true
		delete(f.workspaces.spaces, f.ws)
		r := f.registry()

		_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
			ViaJobToken: false,
			Audit:       claimAudit(),
			WorkspaceID: f.ws,
			Base:        f.base,
			Addresses:   []string{"aws_instance.a"},
			Principal:   "ada",
			JobID:       "job-1",
			Replace:     false,
			Trigger:     "",
		}, f.fence)

		if !errors.Is(err, workspace.ErrClaimDeleted) {
			t.Fatalf("register deleted workspace = %v, want ErrClaimDeleted", err)
		}
	})

	t.Run("locked workspace", func(t *testing.T) {
		t.Parallel()

		f := newClaimFixture()
		w := f.workspaces.spaces[f.ws]
		w.Lock = workspace.Lock{LockedAt: time.Time{}, ID: "lock-1", Holder: "bob", Reason: "", TokenID: "", JobID: ""}
		f.workspaces.spaces[f.ws] = w
		r := f.registry()

		_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
			ViaJobToken: false,
			Audit:       claimAudit(),
			WorkspaceID: f.ws,
			Base:        f.base,
			Addresses:   []string{"aws_instance.a"},
			Principal:   "ada",
			JobID:       "job-1",
			Replace:     false,
			Trigger:     "",
		}, f.fence)

		if !errors.Is(err, workspace.ErrClaimLocked) {
			t.Fatalf("register locked workspace = %v, want ErrClaimLocked", err)
		}
	})

	t.Run("unknown base", func(t *testing.T) {
		t.Parallel()

		f := newClaimFixture()
		r := f.registry()

		_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
			ViaJobToken: false,
			Audit:       claimAudit(),
			WorkspaceID: f.ws,
			Base:        "sv-unknown",
			Addresses:   []string{"aws_instance.a"},
			Principal:   "ada",
			JobID:       "job-1",
			Replace:     false,
			Trigger:     "",
		}, f.fence)

		if !errors.Is(err, workspace.ErrClaimBadBase) {
			t.Fatalf("register unknown base = %v, want ErrClaimBadBase", err)
		}

		if got := f.list(t, r); len(got) != 0 {
			t.Fatalf("list holds %d claims, want none", len(got))
		}
	})
}

// TestClaimBaseOfAnotherVersion: a version store that answers with another
// version, as if the read of the store failed, never gives the touched-base
// check a wrong serial.
func TestClaimBaseOfAnotherVersion(t *testing.T) {
	t.Parallel()

	for name, wrong := range map[string]func(sv *workspace.StateVersion){
		"version store answers another version":   func(sv *workspace.StateVersion) { sv.ID = "sv-other" },
		"version store answers another workspace": func(sv *workspace.StateVersion) { sv.Workspace = "ws-other" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newClaimFixture()
			key := versionKey{ns: f.ns, ws: f.ws, id: f.base}
			sv := f.versions.versions[key]
			wrong(&sv)
			f.versions.versions[key] = sv
			r := f.registry()

			_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
				ViaJobToken: false, Audit: claimAudit(), WorkspaceID: f.ws, Base: f.base,
				Addresses: []string{"aws_instance.a"}, Principal: "ada", JobID: "job-1", Replace: false, Trigger: "",
			}, f.fence)
			if !errors.Is(err, workspace.ErrClaimBadBase) {
				t.Fatalf("register = %v, want ErrClaimBadBase", err)
			}

			if got := f.list(t, r); len(got) != 0 {
				t.Fatalf("list holds %d claims, want none", len(got))
			}
		})
	}
}

// refuse registers a claim of job that the registry must refuse, and returns
// the overlap error. It fails the test when the registry accepts the claim.
func (f *claimFixture) refuse(
	t *testing.T, r *workspace.ClaimRegistry, job string, addresses ...string,
) *workspace.OverlapError {
	t.Helper()

	_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false,
		Audit:       claimAudit(),
		WorkspaceID: f.ws,
		Base:        f.base,
		Addresses:   addresses,
		Principal:   "ada",
		JobID:       job,
		Replace:     false,
		Trigger:     "",
	}, f.fence)

	overlap, _ := errors.AsType[*workspace.OverlapError](err)
	if overlap == nil || !errors.Is(err, workspace.ErrClaimOverlap) {
		t.Fatalf("register of %s = %v, want an overlap error", job, err)
	}

	return overlap
}

// wantRefusedClaim fails the test unless stored is the refused claim of job-2
// that the registry returned in answer, with blocker as its blocker and no
// lease.
func wantRefusedClaim(t *testing.T, stored, answer *workspace.Claim, blocker string) {
	t.Helper()

	if stored.ID == "" || stored.ID != answer.ID || stored.State != workspace.ClaimRefused ||
		stored.BlockerID != blocker || stored.OverlapAddress != "aws_instance.a" || stored.JobID != "job-2" ||
		!stored.LeaseEndsAt.IsZero() || !stored.EndedAt.IsZero() {
		t.Fatalf("stored claim = %+v, want a refused claim of job-2 with blocker %s", stored, blocker)
	}
}

// TestClaimRefusedStored proves that the registry commits the refused claim of
// a job with the 409: the claim has the state refused, the blocker, the
// shared address and the set of the request, and no lease. A retry with the
// same job gets the same claim and stores no second record.
func TestClaimRefusedStored(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()
	set := []string{"aws_instance.a", "aws_instance.b"}

	first := f.register(t, r, "job-1", "aws_instance.a")
	overlap := f.refuse(t, r, "job-2", set...)

	if overlap.Blocker != first.ID || overlap.Address != "aws_instance.a" {
		t.Fatalf("overlap = %+v, want blocker %s at aws_instance.a", overlap, first.ID)
	}

	got := f.list(t, r)
	if len(got) != 2 {
		t.Fatalf("list holds %d claims, want the accepted claim and the refused claim", len(got))
	}

	refused := got[1]
	wantRefusedClaim(t, &refused, &overlap.Refused, first.ID)

	again := f.refuse(t, r, "job-2", set...)
	if again.Refused.ID != refused.ID {
		t.Fatalf("retry claim ID = %q, want %q", again.Refused.ID, refused.ID)
	}

	if after := f.list(t, r); len(after) != 2 {
		t.Fatalf("list holds %d claims after the retry, want 2", len(after))
	}
}

// TestClaimRefusedNotInAcceptedSet proves that a refused claim is not in the
// accepted set: the job of a refused claim gets the refusal and not nil when
// it asks for an apply, and the refused claim blocks no later claim on its
// other address.
func TestClaimRefusedNotInAcceptedSet(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	first := f.register(t, r, "job-1", "aws_instance.a")
	refused := f.refuse(t, r, "job-2", "aws_instance.a", "aws_instance.b").Refused

	err := r.ApplyClaim(t.Context(), f.ws, "job-2", claimplantest.ManagedID("job-2"))

	overlap, _ := errors.AsType[*workspace.OverlapError](err)
	if overlap == nil || overlap.Refused.ID != refused.ID {
		t.Fatalf("apply claim of the refused job = %v, want the refusal %s", err, refused.ID)
	}

	if err := r.ApplyClaim(t.Context(), f.ws, "job-1", claimplantest.ManagedID("job-1")); err != nil {
		t.Fatalf("apply claim of the accepted job = %v, want nil", err)
	}

	later := f.register(t, r, "job-3", "aws_instance.b")
	if later.State != workspace.ClaimAccepted || later.ID == first.ID || later.ID == refused.ID {
		t.Fatalf("later claim = %+v, want a new accepted claim: the refused claim blocks nothing", later)
	}

	if err := r.ApplyClaim(t.Context(), f.ws, "job-3", claimplantest.ManagedID("job-3")); err != nil {
		t.Fatalf("apply claim of the later job = %v, want nil", err)
	}
}

// leasedClaimStore serves the claims of its store with the lease end lease on
// each accepted claim of a job, as a row from another version can hold.
type leasedClaimStore struct {
	*workspace.MemoryClaimStore

	lease time.Time
}

func (s *leasedClaimStore) ListClaims(ctx context.Context, ws workspace.ID) ([]workspace.Claim, error) {
	claims, err := s.MemoryClaimStore.ListClaims(ctx, ws)

	for i := range claims {
		if claims[i].JobID != "" && claims[i].State == workspace.ClaimAccepted {
			claims[i].LeaseEndsAt = s.lease
		}
	}

	return claims, err
}

// TestApplyClaimDeniedAfterLeaseEnd proves that an accepted claim whose lease
// ended passes no apply, also before the sweep ends the claim, and that the
// same claim with a live lease passes.
func TestApplyClaimDeniedAfterLeaseEnd(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000).UTC()

	for _, tc := range []struct {
		name  string
		lease time.Time
		want  error
	}{
		{name: "lease ended", lease: now.Add(-time.Second), want: workspace.ErrClaimRequired},
		{name: "lease ends now", lease: now, want: workspace.ErrClaimRequired},
		{name: "lease live", lease: now.Add(time.Minute), want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newClaimFixture()
			f.register(t, f.registry(), "job-1", "aws_instance.a")

			r, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
				Workspaces:    f.workspaces,
				Versions:      f.versions,
				Deleted:       f.deleted,
				Manual:        nil,
				Plans:         claimplantest.Managed,
				CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
				Store:         &leasedClaimStore{MemoryClaimStore: f.store, lease: tc.lease},
				Now:           func() time.Time { return now },
				Lease:         0,
			})
			if err != nil {
				t.Fatalf("registry: %v", err)
			}

			got := r.ApplyClaim(t.Context(), f.ws, "job-1", claimplantest.ManagedID("job-1"))
			if !errors.Is(got, tc.want) || (tc.want == nil && got != nil) {
				t.Fatalf("apply claim = %v, want %v", got, tc.want)
			}
		})
	}
}

// wantRefusalEntry fails the test unless entry is the audit entry of the
// refusal of the claim refused: the server is the actor, the entry names the
// job, the blocking claim and the overlapping address.
func wantRefusalEntry(t *testing.T, entry *audit.Entry, refused *workspace.Claim, blocker string) {
	t.Helper()

	if entry.Subject != history.ServerSubject || entry.PrincipalKind != audit.PrincipalKindService {
		t.Fatalf("actor = %q (%q), want the server", entry.Subject, entry.PrincipalKind)
	}

	if entry.JobID != "job-2" || entry.ObjectID != refused.ID {
		t.Fatalf("entry job = %q, object = %q, want job-2 and %q", entry.JobID, entry.ObjectID, refused.ID)
	}

	changes := map[string]string{}

	for _, c := range entry.Changes {
		changes[c.Key] = c.New
	}

	if changes["blockerId"] != blocker || changes["overlapAddress"] != "aws_instance.a" ||
		changes["state"] != string(workspace.ClaimRefused) {
		t.Fatalf("entry changes = %v, want blocker %s at aws_instance.a, state refused", changes, blocker)
	}
}

// TestClaimRefusedAudit proves that a refusal writes one audit entry with the
// refused claim, the blocking claim, the job, the overlapping address and the
// server as the actor, and that a retry of the same job writes no second entry.
func TestClaimRefusedAudit(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	first := f.register(t, r, "job-1", "aws_instance.a")
	refused := f.refuse(t, r, "job-2", "aws_instance.a", "aws_instance.b").Refused

	refusals := func() []audit.Entry {
		var out []audit.Entry

		for _, e := range f.store.Entries() {
			if e.ObjectID == refused.ID {
				out = append(out, e)
			}
		}

		return out
	}

	got := refusals()
	if len(got) != 1 {
		t.Fatalf("audit holds %d entries of the refused claim, want 1", len(got))
	}

	wantRefusalEntry(t, &got[0], &refused, first.ID)

	retry := f.refuse(t, r, "job-2", "aws_instance.a", "aws_instance.b")
	if retry.Refused.ID != refused.ID {
		t.Fatalf("retry claim ID = %q, want %q", retry.Refused.ID, refused.ID)
	}

	if after := refusals(); len(after) != 1 {
		t.Fatalf("audit holds %d entries of the refused claim after the retry, want 1", len(after))
	}

	other := f.refuse(t, r, "job-3", "aws_instance.a")
	if other.Refused.ID == refused.ID {
		t.Fatalf("refusal of job-3 reuses claim ID %q", other.Refused.ID)
	}

	if total := len(f.store.Entries()); total != 3 {
		t.Fatalf("audit holds %d entries, want 3: one accept and one refusal for each of two jobs", total)
	}
}

// TestClaimStaleFenceRefused proves that a write with a stale fence is
// refused, as in the fenced stores.
func TestClaimStaleFenceRefused(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	f.register(t, r, "job-1", "aws_instance.a")

	stale := f.fence
	stale.FailoverVersion++

	_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false,
		Audit:       claimAudit(),
		WorkspaceID: f.ws,
		Base:        f.base,
		Addresses:   []string{"aws_instance.b"},
		Principal:   "ada",
		JobID:       "job-2",
		Replace:     false,
		Trigger:     "",
	}, stale)

	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("register stale fence = %v, want ErrFenced", err)
	}
}

// TestRegisterRefusesHostileAddress proves that the registry refuses a claim
// with a long address or an address with a hidden character, with the
// handler bypassed, and stores no claim.
func TestRegisterRefusesHostileAddress(t *testing.T) {
	t.Parallel()

	for name, address := range map[string]string{
		"1024 bytes":         strings.Repeat("a", 1024),
		"460 characters":     strings.Repeat("é", 460),
		"257 characters":     strings.Repeat("a", 257),
		"bidirectional mark": "aws_instance.a" + string(rune(0x202e)) + "b",
		"NUL":                "aws_instance.a\x00b",
		"CR and LF":          "aws_instance.a\r\nb",
		"format character":   "aws_instance.a" + string(rune(0x200b)) + "b",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newClaimFixture()
			r := f.registry()

			_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
				ViaJobToken: false,
				Audit:       claimAudit(),
				WorkspaceID: f.ws,
				Base:        f.base,
				Addresses:   []string{address},
				Principal:   "ada",
				JobID:       "job-1",
				Replace:     false,
				Trigger:     "",
			}, f.fence)

			if !errors.Is(err, workspace.ErrClaimTooLarge) && !errors.Is(err, workspace.ErrClaimInvalid) {
				t.Fatalf("register = %v, want ErrClaimTooLarge or ErrClaimInvalid", err)
			}

			if got := f.list(t, r); len(got) != 0 {
				t.Fatalf("list holds %d claims, want none", len(got))
			}
		})
	}
}

// TestValidateNewClaimRefusesHostileAddress proves that the check that each
// store makes before an insert refuses a hostile address on its own, with the
// registry and the handler out of the path.
func TestValidateNewClaimRefusesHostileAddress(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	valid := f.register(t, f.registry(), "job-1", "aws_instance.a")

	if err := workspace.ValidateNewClaim(valid); err != nil {
		t.Fatalf("validate a valid claim = %v, want nil", err)
	}

	for name, address := range map[string]string{
		"460 characters":     strings.Repeat("é", 460),
		"bidirectional mark": "aws_instance.a" + string(rune(0x202e)) + "b",
		"NUL":                "aws_instance.a\x00b",
		"CR and LF":          "aws_instance.a\r\nb",
		"format character":   "aws_instance.a" + string(rune(0x200b)) + "b",
		"invalid UTF-8":      "aws_instance.a\xff",
	} {
		c := valid
		c.Addresses = []string{address}

		err := workspace.ValidateNewClaim(c)
		if !errors.Is(err, workspace.ErrClaimTooLarge) && !errors.Is(err, workspace.ErrClaimInvalid) {
			t.Fatalf("validate %s = %v, want ErrClaimTooLarge or ErrClaimInvalid", name, err)
		}
	}
}

// TestApplyClaimEmptyJobIDRefused proves that ApplyClaim with an empty job ID
// is refused while the accepted claim of the local wrapper, which has no job
// ID, exists. The stores and the handler do not decide this case.
func TestApplyClaimEmptyJobIDRefused(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	f.register(t, r, "", "aws_instance.a")

	err := r.ApplyClaim(t.Context(), f.ws, "", claimplantest.ManagedID(""))
	if !errors.Is(err, workspace.ErrClaimRequired) {
		t.Fatalf("apply claim with no job ID = %v, want ErrClaimRequired", err)
	}
}

// TestClaimTouchOrderIsTheFinalizeTime sends touches straight to the store and
// registers a claim on the base. The finalize time orders a touch against the
// base, never the serial: a restore of an older version and a forced upload
// commit a lower serial after the base.
func TestClaimTouchOrderIsTheFinalizeTime(t *testing.T) {
	t.Parallel()

	base := fixtureBaseFinalizedAt()

	tests := []struct {
		name      string
		version   workspace.StateVersionID
		at        time.Time
		baseAt    time.Time
		wantStale bool
	}{
		{
			"version finalized after the base, as after a restore of an older version",
			"sv-rolled-back",
			base.Add(time.Minute),
			base,
			true,
		},
		{"version finalized after the base", "sv-2", base.Add(time.Minute), base, true},
		{"other version finalized at the time of the base", "sv-tie", base, base, true},
		{"base with no finalize time", "sv-0", base.Add(-time.Hour), time.Time{}, true},
		{"version finalized before the base", "sv-0", base.Add(-time.Minute), base, false},
		{"touch of the base itself", "sv-1", base, base, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newClaimFixture()
			key := versionKey{ns: f.ns, ws: f.ws, id: f.base}
			sv := f.versions.versions[key]
			sv.FinalizedAt = tc.baseAt
			f.versions.versions[key] = sv
			r := f.registry()

			touch := workspace.ClaimTouch{
				Version: tc.version, FinalizedAt: tc.at, Addresses: []string{"aws_instance.a"}, All: false,
			}
			if err := f.store.AddClaimTouch(t.Context(), f.fence, f.ws, touch); err != nil {
				t.Fatalf("add touch: %v", err)
			}

			_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
				ViaJobToken: false, Audit: claimAudit(), WorkspaceID: f.ws, Base: f.base,
				Addresses: []string{"aws_instance.a"}, Principal: "ada", JobID: "job-1", Replace: false, Trigger: "",
			}, f.fence)

			touched, _ := errors.AsType[*workspace.TouchedBaseError](err)
			if tc.wantStale && (touched == nil || touched.Version != tc.version) {
				t.Fatalf("register = %v, want a TouchedBaseError of %s", err, tc.version)
			}

			if !tc.wantStale && err != nil {
				t.Fatalf("register = %v, want the claim", err)
			}
		})
	}
}

// TestNoteCommittedTakesTheStoredFinalizeTime gives NoteCommitted a version
// whose finalize time is older than the time the store stamped, as a caller
// holds before the store moves the stamp after the latest finalize. The touch
// takes the stored time, so a claim on the base is stale.
func TestNoteCommittedTakesTheStoredFinalizeTime(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	r := f.registry()

	stored := f.addVersion("sv-2", fixtureBaseFinalizedAt().Add(time.Minute))
	held := stored
	held.FinalizedAt = fixtureBaseFinalizedAt().Add(-time.Minute)

	if err := r.NoteCommitted(t.Context(), f.fence, &held, []string{"aws_instance.a"}); err != nil {
		t.Fatalf("note committed: %v", err)
	}

	_, err := r.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false, Audit: claimAudit(), WorkspaceID: f.ws, Base: f.base,
		Addresses: []string{"aws_instance.a"}, Principal: "ada", JobID: "job-1", Replace: false, Trigger: "",
	}, f.fence)
	if touched, _ := errors.AsType[*workspace.TouchedBaseError](err); touched == nil || touched.Version != "sv-2" {
		t.Fatalf("register = %v, want a TouchedBaseError of sv-2", err)
	}
}

// TestNoteCommittedRefusesAVersionThatDidNotCommit sends NoteCommitted the
// versions that the store cannot give a finalize time for. Each records no
// touch.
func TestNoteCommittedRefusesAVersionThatDidNotCommit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		store func(f *claimFixture, sv *workspace.StateVersion)
		want  error
	}{
		{
			"version the store does not hold", func(*claimFixture, *workspace.StateVersion) {},
			workspace.ErrStateVersionNotFound,
		},
		{"pending version", func(f *claimFixture, sv *workspace.StateVersion) {
			stored := f.addVersion(sv.ID, time.Time{})
			stored.Status = workspace.StatusPending
			f.versions.versions[versionKey{ns: f.ns, ws: f.ws, id: sv.ID}] = stored
		}, workspace.ErrClaimInvalid},
		{"store answers another version", func(f *claimFixture, sv *workspace.StateVersion) {
			stored := f.addVersion(sv.ID, fixtureBaseFinalizedAt().Add(time.Minute))
			stored.ID = "sv-other"
			f.versions.versions[versionKey{ns: f.ns, ws: f.ws, id: sv.ID}] = stored
		}, workspace.ErrClaimInvalid},
		{"store answers another workspace", func(f *claimFixture, sv *workspace.StateVersion) {
			stored := f.addVersion(sv.ID, fixtureBaseFinalizedAt().Add(time.Minute))
			stored.Workspace = "ws-other"
			f.versions.versions[versionKey{ns: f.ns, ws: f.ws, id: sv.ID}] = stored
		}, workspace.ErrClaimInvalid},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newClaimFixture()
			r := f.registry()
			sv := fixtureBaseVersion("sv-2", f.ws)
			sv.FinalizedAt = fixtureBaseFinalizedAt().Add(time.Minute)
			tc.store(f, &sv)

			err := r.NoteCommitted(t.Context(), f.fence, &sv, []string{"aws_instance.a"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("note committed = %v, want %v", err, tc.want)
			}

			// The refused touch is not in the store: a claim on the base and
			// the address is accepted.
			f.register(t, r, "job-1", "aws_instance.a")
		})
	}
}

// TestRegisterAfterClaimUpload checks that an upload does not invalidate the
// holder when another job registers, and that registration keeps its serial.
func TestRegisterAfterClaimUpload(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	registry := f.registry()
	first := f.register(t, registry, "job-1", "aws_instance.a")
	if err := f.store.RecordClientSerial(f.ws, first.ID, 7); err != nil {
		t.Fatalf("record the client serial: %v", err)
	}

	f.register(t, registry, "job-2", "aws_instance.b")
	retry := f.register(t, registry, "job-1", "aws_instance.a")
	if retry.ID != first.ID || retry.LastClientSerial == nil || *retry.LastClientSerial != 7 {
		t.Fatalf("retry = %+v, want the first claim with client serial 7", retry)
	}

	if err := workspace.ValidateNewClaim(retry); !errors.Is(err, workspace.ErrClaimInvalid) {
		t.Fatalf("validate as a new claim = %v, want ErrClaimInvalid", err)
	}
}
