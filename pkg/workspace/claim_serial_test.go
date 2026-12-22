package workspace_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// errClaimsDown stands in for a claim store that cannot list the claims.
var errClaimsDown = errors.New("claim store down")

// serialContent returns the state with the given client serial and the instances
// null_resource.a and null_resource.b, whose IDs are a and b.
func serialContent(serial int64, a, b string) string {
	resource := func(name, id string) string {
		return fmt.Sprintf(`{"mode":"managed","type":"null_resource","name":%q,"provider":"p",`+
			`"instances":[{"schema_version":0,"attributes":{"id":%q}}]}`, name, id)
	}

	return fmt.Sprintf(`{"version":4,"serial":%d,"lineage":"l1","outputs":{},"resources":[%s,%s]}`,
		serial, resource("a", a), resource("b", b))
}

// newSerialFixture returns a fixture whose workspace has the base state of
// serial 1, the accepted claims of job-a and job-b on that base, and the lock
// of alice. wrap is the claim store of the service, as in newFixtureClaims.
func newSerialFixture(
	t *testing.T, wrap func(*workspace.MemoryClaimStore) workspace.ClaimStore,
) (fixture, workspace.StateVersion) {
	t.Helper()

	f := newFixtureClaims(t, mergeFixtureDeps(t), wrap)

	return f, pushPairBase(t, f, serialContent(1, "a0", "b0"))
}

// declareAs declares content for job with the given client serial.
func declareAs(t *testing.T, f fixture, job string, serial int64, content string) (workspace.PendingState, error) {
	t.Helper()

	return f.svc.BeginState(workspace.WithJob(t.Context(), job), f.ws.ID, "alice",
		newState("l1", serial, content), authority(forcedOnly(), noRecord))
}

// mustDeclareAs is declareAs for a declare that must succeed.
func mustDeclareAs(t *testing.T, f fixture, job string, serial int64, content string) workspace.PendingState {
	t.Helper()

	pending, err := declareAs(t, f, job, serial, content)
	if err != nil {
		t.Fatalf("declare client serial %d of %s: %v", serial, job, err)
	}

	return pending
}

// publishSerials names the client serial of an upload and the serial that the
// server gives the merged version.
type publishSerials struct {
	client int64
	server int64
}

// uploadPending uploads content for pending.
func uploadPending(
	t *testing.T, f fixture, pending workspace.PendingState, content string,
) (workspace.StateVersion, error) {
	t.Helper()

	return f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(content))
}

// mustPublish declares and uploads content for job with the client serial and
// checks the serial that the server gives.
func mustPublish(t *testing.T, f fixture, job, content string, serials publishSerials) {
	t.Helper()

	serial, want := serials.client, serials.server

	got, err := uploadPending(t, f, mustDeclareAs(t, f, job, serial, content), content)
	if err != nil {
		t.Fatalf("upload client serial %d of %s: %v", serial, job, err)
	}

	if got.Serial != want {
		t.Fatalf("client serial %d of %s got the serial %d, want %d", serial, job, got.Serial, want)
	}
}

// TestClaimSerial_OverlappingAppliesSameSerial proves that two applies from one
// base publish the same client serial: the serial of each claim follows its
// base, and the server gives each merged version the next serial.
func TestClaimSerial_OverlappingAppliesSameSerial(t *testing.T) {
	t.Parallel()

	f, _ := newSerialFixture(t, nil)
	mustPublish(t, f, "job-a", serialContent(2, "a1", "b0"), publishSerials{client: 2, server: 2})
	mustPublish(t, f, "job-b", serialContent(2, "a0", "b1"), publishSerials{client: 2, server: 3})

	cur, err := f.svc.Current(t.Context(), f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}

	body := readBody(t, f, cur)
	for _, want := range []string{`"id":"a1"`, `"id":"b1"`, `"serial":3`} {
		if !strings.Contains(body, want) {
			t.Fatalf("merged state has no %s: %s", want, body)
		}
	}
}

// TestClaimSerial_Declare proves the serial rule of a declare under a live
// claim: the client serial must be higher than the serial of the base, then
// higher than the last client serial of the same claim, whatever the serial of
// the current state is.
func TestClaimSerial_Declare(t *testing.T) {
	t.Parallel()

	f, base := newSerialFixture(t, nil)

	if _, err := declareAs(t, f, "job-b", base.Serial, serialContent(1, "a0", "b1")); !errors.Is(
		err, workspace.ErrStaleSerial,
	) {
		t.Fatalf("client serial of the base: %v, want ErrStaleSerial", err)
	}

	// The client serial of job-a runs ahead of the serial of the server.
	mustPublish(t, f, "job-a", serialContent(7, "a1", "b0"), publishSerials{client: 7, server: 2})

	for _, serial := range []int64{3, 6, 7} {
		_, err := declareAs(t, f, "job-a", serial, serialContent(serial, "a1", "b0"))
		if !errors.Is(err, workspace.ErrStaleSerial) {
			t.Fatalf("client serial %d after 7: %v, want ErrStaleSerial", serial, err)
		}
	}

	mustDeclareAs(t, f, "job-a", 8, serialContent(8, "a1", "b0"))
	// The serials of job-a do not move the serial of the claim of job-b.
	mustDeclareAs(t, f, "job-b", 2, serialContent(2, "a0", "b1"))
}

// TestClaimSerial_PendingVersionDoesNotAdvance proves that only a committed
// upload moves the last client serial: a declare whose upload never came
// leaves the same serial free for a repeated create.
func TestClaimSerial_PendingVersionDoesNotAdvance(t *testing.T) {
	t.Parallel()

	f, _ := newSerialFixture(t, nil)
	content := serialContent(2, "a1", "b0")
	mustDeclareAs(t, f, "job-a", 2, content)
	mustDeclareAs(t, f, "job-a", 9, serialContent(9, "a1", "b0"))
	mustPublish(t, f, "job-a", content, publishSerials{client: 2, server: 2})

	if _, err := declareAs(t, f, "job-a", 2, content); !errors.Is(err, workspace.ErrStaleSerial) {
		t.Fatalf("repeated create after the commit: %v, want ErrStaleSerial", err)
	}
}

// TestClaimSerial_SecondPendingUpload proves that the upload checks the client
// serial again: of two versions declared with one client serial under one
// claim, only the first upload commits.
func TestClaimSerial_SecondPendingUpload(t *testing.T) {
	t.Parallel()

	f, _ := newSerialFixture(t, nil)
	content := serialContent(2, "a1", "b0")
	first := mustDeclareAs(t, f, "job-a", 2, content)
	second := mustDeclareAs(t, f, "job-a", 2, content)

	committed, err := uploadPending(t, f, first, content)
	if err != nil {
		t.Fatalf("first upload: %v", err)
	}

	if _, err = uploadPending(t, f, second, content); !errors.Is(err, workspace.ErrStaleSerial) {
		t.Fatalf("second upload of one client serial: %v, want ErrStaleSerial", err)
	}

	requireUnchanged(t, f, committed, second.Version.ID)

	// The capability of the committed version still answers its own retry.
	if _, err = uploadPending(t, f, first, content); err != nil {
		t.Fatalf("retry of the committed upload: %v", err)
	}
}

// mapClaims returns the change of a claim list that applies change to each
// claim.
func mapClaims(change func(c *workspace.Claim)) func([]workspace.Claim) []workspace.Claim {
	return func(claims []workspace.Claim) []workspace.Claim {
		for i := range claims {
			change(&claims[i])
		}

		return claims
	}
}

// whenArmed returns list for a claim store that applies it only while armed is
// true. A nil list changes nothing.
func whenArmed(
	armed *bool, list func([]workspace.Claim) []workspace.Claim,
) func([]workspace.Claim) []workspace.Claim {
	return func(claims []workspace.Claim) []workspace.Claim {
		if !*armed || list == nil {
			return claims
		}

		return list(claims)
	}
}

// TestClaimSerial_UploadRefusedBeforeTheMerge proves the check of the upload on
// its own: a second version with the same client serial is refused before the
// server reads its body.
func TestClaimSerial_UploadRefusedBeforeTheMerge(t *testing.T) {
	t.Parallel()

	f, _ := newSerialFixture(t, nil)
	content := serialContent(2, "a1", "b0")
	second := mustDeclareAs(t, f, "job-a", 2, content)
	mustPublish(t, f, "job-a", content, publishSerials{client: 2, server: 2})

	body := strings.NewReader(content)

	_, err := f.svc.MergeStateUpload(t.Context(), second.Version.ID, second.Upload, body)
	if !errors.Is(err, workspace.ErrStaleSerial) || body.Len() != len(content) {
		t.Fatalf("second upload: %v with %d bytes left, want ErrStaleSerial with %d", err, body.Len(), len(content))
	}
}

// TestClaimSerial_StoreRefusal proves the check of the commit on its own. The
// service reads a claim with no client serial, as if the other upload committed
// after that read. The refusal of the store keeps its class, and the merged
// blob is deleted.
func TestClaimSerial_StoreRefusal(t *testing.T) {
	t.Parallel()

	armed := false
	f, _ := newSerialFixture(t, func(inner *workspace.MemoryClaimStore) workspace.ClaimStore {
		return &hostileClaimStore{
			MemoryClaimStore: inner, touchErr: nil,
			list: whenArmed(&armed, mapClaims(func(c *workspace.Claim) { c.LastClientSerial = nil })),
		}
	})
	content := serialContent(2, "a1", "b0")
	second := mustDeclareAs(t, f, "job-a", 2, content)
	mustPublish(t, f, "job-a", content, publishSerials{client: 2, server: 2})

	before := len(listStateBlobs(t, f.blobs, f.ws.ID))
	armed = true

	_, err := uploadPending(t, f, second, content)
	if _, ok := errors.AsType[*workspace.StaleClientSerialError](err); !ok ||
		errors.Is(err, workspace.ErrInstanceConflict) {
		t.Fatalf("second upload: %v, want a stale client serial and no instance conflict", err)
	}

	if after := len(listStateBlobs(t, f.blobs, f.ws.ID)); after != before {
		t.Fatalf("state blobs after the refusal = %d, want %d", after, before)
	}
}

// TestClaimSerial_NoLiveClaimKeepsTheRule proves that a job without a live
// claim on the workspace follows the serial of the current state.
func TestClaimSerial_NoLiveClaimKeepsTheRule(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		job  string
		// list changes the claims that the store returns.
		list func(claims []workspace.Claim) []workspace.Claim
		end  bool
	}{
		{name: "no job", job: "", list: nil, end: false},
		{name: "a job with no claim", job: "job-c", list: nil, end: false},
		{name: "an ended claim", job: "job-b", list: nil, end: true},
		{
			name: "a claim whose lease ended", job: "job-b", end: false,
			list: mapClaims(func(c *workspace.Claim) { c.LeaseEndsAt = c.StartedAt }),
		},
		{
			name: "a claim of another workspace", job: "job-b", end: false,
			list: mapClaims(func(c *workspace.Claim) { c.WorkspaceID = "ws-other" }),
		},
		{
			// The base of the claim is serial 1. A write with no job that took
			// the claim would compare the serial with it.
			name: "no job, live wrapper claim", job: "", end: false,
			list: mapClaims(func(c *workspace.Claim) {
				if c.JobID == "job-b" {
					c.JobID, c.LeaseEndsAt = "", c.StartedAt.Add(24*time.Hour)
				}
			}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			armed := false
			f, _ := newSerialFixture(t, func(inner *workspace.MemoryClaimStore) workspace.ClaimStore {
				return &hostileClaimStore{
					MemoryClaimStore: inner, touchErr: nil,
					list: whenArmed(&armed, tc.list),
				}
			})
			mustPublish(t, f, "job-a", serialContent(2, "a1", "b0"), publishSerials{client: 2, server: 2})

			armed = true

			if tc.end {
				fence := namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}

				_, err := f.claims.EndClaimsByJob(t.Context(), fence, tc.job, workspace.ClaimEndedByJob, *f.now)
				if err != nil {
					t.Fatal(err)
				}
			}

			_, err := declareAs(t, f, tc.job, 2, serialContent(2, "a0", "b1"))
			if !errors.Is(err, workspace.ErrStaleSerial) {
				t.Fatalf("serial of the current state: %v, want ErrStaleSerial", err)
			}

			mustDeclareAs(t, f, tc.job, 3, serialContent(3, "a0", "b1"))
		})
	}
}

// failingClaims is a claim store whose list fails while down is true.
type failingClaims struct {
	*workspace.MemoryClaimStore

	down bool
}

// ListClaims implements workspace.ClaimStore.
func (s *failingClaims) ListClaims(ctx context.Context, ws workspace.ID) ([]workspace.Claim, error) {
	if s.down {
		return nil, errClaimsDown
	}

	return s.MemoryClaimStore.ListClaims(ctx, ws)
}

// TestClaimSerial_DeclareFailsClosed proves that a claim store that fails, and
// a claim whose base is gone or belongs to another workspace, refuse the
// declare of the job. No version is stored.
func TestClaimSerial_DeclareFailsClosed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		want error
		hurt func(f fixture, claims *failingClaims, base workspace.StateVersionID)
		name string
	}{
		{
			name: "the claim store fails", want: errClaimsDown,
			hurt: func(_ fixture, claims *failingClaims, _ workspace.StateVersionID) { claims.down = true },
		},
		{
			name: "the base is gone", want: workspace.ErrBaseSuperseded,
			hurt: func(f fixture, _ *failingClaims, base workspace.StateVersionID) {
				f.store.mu.Lock()
				defer f.store.mu.Unlock()
				delete(f.store.versions, base)
			},
		},
		{
			name: "the base is of another workspace", want: workspace.ErrBaseSuperseded,
			hurt: func(f fixture, _ *failingClaims, base workspace.StateVersionID) {
				f.store.mu.Lock()
				defer f.store.mu.Unlock()
				sv := f.store.versions[base]
				sv.Workspace = "ws-other"
				f.store.versions[base] = sv
			},
		},
		{
			name: "the base is not finalized", want: workspace.ErrBaseSuperseded,
			hurt: func(f fixture, _ *failingClaims, base workspace.StateVersionID) {
				f.store.mu.Lock()
				defer f.store.mu.Unlock()
				sv := f.store.versions[base]
				sv.Status = workspace.StatusPending
				f.store.versions[base] = sv
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var claims *failingClaims

			f, base := newSerialFixture(t, func(inner *workspace.MemoryClaimStore) workspace.ClaimStore {
				claims = &failingClaims{MemoryClaimStore: inner, down: false}

				return claims
			})
			mustPublish(t, f, "job-a", serialContent(2, "a1", "b0"), publishSerials{client: 2, server: 2})
			tc.hurt(f, claims, base.ID)

			before := pendingOf(t, f)

			// Serial 3 follows the current state, so the rule for a write with
			// no claim would accept it.
			if _, err := declareAs(t, f, "job-b", 3, serialContent(3, "a0", "b1")); !errors.Is(err, tc.want) {
				t.Fatalf("declare: %v, want %v", err, tc.want)
			}

			if after := pendingOf(t, f); after != before {
				t.Fatalf("pending versions = %d, want %d", after, before)
			}
		})
	}
}

// pendingOf returns the count of pending versions of the workspace of f.
func pendingOf(t *testing.T, f fixture) int {
	t.Helper()

	n, err := f.store.CountPendingStateVersions(t.Context(), f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}

	return n
}

// TestClaimSerial_NoClaimStore proves that a service with no claim store
// declares the version of a job with the rule for a write with no claim.
func TestClaimSerial_NoClaimStore(t *testing.T) {
	t.Parallel()

	f, base := newSerialFixture(t, nil)

	svc, err := workspace.NewService(workspace.Config{
		BlobSweep:          workspacetest.BlobSweep(t),
		BlobGuard:          blobguardtest.None{},
		OnDeleteWait:       nil,
		ManualLocks:        nil,
		JobWrites:          jobwritestest.AnyJob[workspace.ID]{},
		Workspaces:         f.store,
		States:             f.store,
		Blobs:              f.blobs,
		Namespaces:         f.namespaces,
		OutOfScope:         workspacetest.NewRefusals(),
		Sealer:             f.secrets,
		Logger:             nil,
		Now:                func() time.Time { return *f.now },
		MaxStateBytes:      0,
		MaxPendingVersions: 0,
		Retention:          0,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	f.svc = svc

	if _, err = declareAs(t, f, "job-a", base.Serial, serialContent(1, "a1", "b0")); !errors.Is(
		err, workspace.ErrStaleSerial,
	) {
		t.Fatalf("serial of the current state: %v, want ErrStaleSerial", err)
	}

	mustDeclareAs(t, f, "job-a", 2, serialContent(2, "a1", "b0"))
}

// TestClaimSerial_BaseGoneAtTheCommit proves that a commit that the store
// refuses because the base is gone deletes the merged blob. The base goes after
// the merge read it.
func TestClaimSerial_BaseGoneAtTheCommit(t *testing.T) {
	t.Parallel()

	f, base := newSerialFixture(t, nil)
	mustPublish(t, f, "job-a", serialContent(2, "a1", "b0"), publishSerials{client: 2, server: 2})

	content := serialContent(2, "a0", "b1")
	pending := mustDeclareAs(t, f, "job-b", 2, content)
	before := len(listStateBlobs(t, f.blobs, f.ws.ID))
	reached := false
	f.store.beforeFinalize = func(workspace.StateVersion) {
		f.store.mu.Lock()
		defer f.store.mu.Unlock()

		reached = true
		delete(f.store.versions, base.ID)
	}

	_, err := uploadPending(t, f, pending, content)
	if !errors.Is(err, workspace.ErrBaseSuperseded) || !reached {
		t.Fatalf("upload = %v, reached the commit = %t; want ErrBaseSuperseded at the commit", err, reached)
	}

	if after := len(listStateBlobs(t, f.blobs, f.ws.ID)); after != before {
		t.Fatalf("state blobs after the refusal = %d, want %d", after, before)
	}
}

// TestClaimSerial_DocumentDiffersFromTheDeclare sends documents whose serial
// is not the declared one under a claim, plain and forced. Each upload is
// refused, stores nothing and does not move the last client serial.
func TestClaimSerial_DocumentDiffersFromTheDeclare(t *testing.T) {
	t.Parallel()

	good := serialContent(7, "a1", "b0")

	for _, tc := range []struct {
		name    string
		content string
	}{
		{name: "a lower serial", content: serialContent(5, "a1", "b0")},
		{name: "a higher serial", content: serialContent(8, "a1", "b0")},
		{name: "no serial", content: strings.Replace(good, `"serial":7,`, "", 1)},
		{name: "a null serial", content: strings.Replace(good, `"serial":7`, `"serial":null`, 1)},
		{name: "a string serial", content: strings.Replace(good, `"serial":7`, `"serial":"7"`, 1)},
		{name: "a fraction", content: strings.Replace(good, `"serial":7`, `"serial":7.5`, 1)},
		{
			name:    "a serial above 64 bits",
			content: strings.Replace(good, `"serial":7`, `"serial":18446744073709551623`, 1),
		},
	} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, forced %t", tc.name, force), func(t *testing.T) {
				t.Parallel()

				in := newState("l1", 7, tc.content)
				in.Force = force
				checkDocumentSerialRefused(t, in, tc.content)
			})
		}
	}
}

// checkDocumentSerialRefused declares in for job-a and uploads content, whose
// serial is not the declared one. The upload is refused and changes nothing,
// and the claim still takes the serial after its base.
func checkDocumentSerialRefused(t *testing.T, in workspace.NewState, content string) {
	t.Helper()

	f, base := newSerialFixture(t, nil)
	enableForcedWrite(t.Context(), t, f)

	pending, err := f.svc.BeginState(workspace.WithJob(t.Context(), "job-a"), f.ws.ID, "alice",
		in, authority(forcedOnly(), noRecord))
	if err != nil {
		t.Fatalf("declare: %v", err)
	}

	before := len(listStateBlobs(t, f.blobs, f.ws.ID))

	_, err = uploadPending(t, f, pending, content)
	if !errors.Is(err, workspace.ErrSerialMismatch) || !errors.Is(err, workspace.ErrInvalidState) {
		t.Fatalf("upload: %v, want ErrSerialMismatch and ErrInvalidState", err)
	}

	requireUnchanged(t, f, base, pending.Version.ID)

	if after := len(listStateBlobs(t, f.blobs, f.ws.ID)); after != before {
		t.Fatalf("state blobs after the refusal = %d, want %d", after, before)
	}

	mustPublish(t, f, "job-a", serialContent(2, "a1", "b0"), publishSerials{client: 2, server: 2})
}

// TestClaimSerial_UnreadableSerialIsNotZero proves that a document with no
// serial does not match a declared serial of 0, which only a forced declare can
// have under a claim.
func TestClaimSerial_UnreadableSerialIsNotZero(t *testing.T) {
	t.Parallel()

	f, base := newSerialFixture(t, nil)
	enableForcedWrite(t.Context(), t, f)

	content := strings.Replace(serialContent(0, "a1", "b0"), `"serial":0,`, "", 1)
	in := newState("l1", 0, content)
	in.Force = true

	pending, err := f.svc.BeginState(workspace.WithJob(t.Context(), "job-a"), f.ws.ID, "alice",
		in, authority(forcedOnly(), noRecord))
	if err != nil {
		t.Fatalf("forced declare: %v", err)
	}

	if _, err = uploadPending(t, f, pending, content); !errors.Is(err, workspace.ErrSerialMismatch) {
		t.Fatalf("upload with no serial, declared 0: %v, want ErrSerialMismatch", err)
	}

	requireUnchanged(t, f, base, pending.Version.ID)
}

// TestClaimSerial_KeepsTheLineageCheck proves that a live claim does not skip
// the lineage check of the declare.
func TestClaimSerial_KeepsTheLineageCheck(t *testing.T) {
	t.Parallel()

	f, _ := newSerialFixture(t, nil)
	content := serialContent(2, "a1", "b0")

	_, err := f.svc.BeginState(workspace.WithJob(t.Context(), "job-a"), f.ws.ID, "alice",
		newState("l2", 2, content), authority(forcedOnly(), noRecord))
	if !errors.Is(err, workspace.ErrLineageMismatch) {
		t.Fatalf("other lineage under a claim: %v, want ErrLineageMismatch", err)
	}
}

// TestClaimSerial_Forced proves that a forced upload under a claim skips the
// serial check and sets the last client serial, as a forced upload with no
// claim sets the serial of the current state.
func TestClaimSerial_Forced(t *testing.T) {
	t.Parallel()

	f, _ := newSerialFixture(t, nil)
	enableForcedWrite(t.Context(), t, f)
	mustPublish(t, f, "job-a", serialContent(7, "a1", "b0"), publishSerials{client: 7, server: 2})

	// The upload repeats null_resource.a, so it holds the same instance as the
	// current state and is no instance conflict.
	content := serialContent(0, "a1", "b0")
	in := newState("l1", 0, content)
	in.Force = true

	pending, err := f.svc.BeginState(workspace.WithJob(t.Context(), "job-a"), f.ws.ID, "alice",
		in, authority(forcedOnly(), noRecord))
	if err != nil {
		t.Fatalf("forced declare: %v", err)
	}

	got, err := uploadPending(t, f, pending, content)
	if err != nil || got.Serial != 3 {
		t.Fatalf("forced upload = serial %d, %v; want serial 3", got.Serial, err)
	}

	if _, err = declareAs(t, f, "job-a", 0, content); !errors.Is(err, workspace.ErrStaleSerial) {
		t.Fatalf("client serial 0 after a forced 0: %v, want ErrStaleSerial", err)
	}

	mustPublish(t, f, "job-a", serialContent(1, "a1", "b0"), publishSerials{client: 1, server: 4})
}

// TestClaimSerial_UnlockedWriteKeepsTheRule proves that a write without the
// workspace lock follows the current state, also for a job with a live claim:
// its upload does not merge.
func TestClaimSerial_UnlockedWriteKeepsTheRule(t *testing.T) {
	t.Parallel()

	f, _ := newSerialFixture(t, nil)
	mustPublish(t, f, "job-a", serialContent(2, "a1", "b0"), publishSerials{client: 2, server: 2})

	unlocked := namespace.Overrides{Forced: false, Unlocked: true}
	if _, err := f.namespaces.SetOverrides(t.Context(), f.ws.Ref.Namespace, unlocked); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.SetOverrides(t.Context(), f.ws.ID, unlocked); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Unlock(t.Context(), f.ws.ID, "alice"); err != nil {
		t.Fatal(err)
	}

	_, err := f.svc.BeginState(workspace.WithJob(t.Context(), "job-b"), f.ws.ID, "alice",
		newState("l1", 2, serialContent(2, "a0", "b1")), authority(unlocked, noRecord))
	if !errors.Is(err, workspace.ErrStaleSerial) {
		t.Fatalf("unlocked write at the serial of the current state: %v, want ErrStaleSerial", err)
	}
}
