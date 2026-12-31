package workspace_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func wholeWriters() map[string]stateSender {
	return map[string]stateSender{"stream": streamState, "declare": uploadState((*workspace.Service).MergeStateUpload)}
}

func TestWholeEndDuringBody(t *testing.T) {
	t.Parallel()
	for name, write := range wholeWriters() {
		for _, scenario := range []string{"job only", "job and claim"} {
			t.Run(name+"/"+scenario, func(t *testing.T) { t.Parallel(); testEndDuringBody(t, write, name, scenario) })
		}
	}
}

func testEndDuringBody(t *testing.T, write stateSender, name, scenario string) {
	t.Helper()
	f := wholeFixture(t, strictBase())
	ctx := asJob(t.Context(), "job-a")
	jobs := jobwritestest.Jobs[workspace.ID]{
		{ID: "job-a", Holds: f.ws.ID, PassedApply: true, Ended: false, Canceling: false, StepRuns: false},
	}
	cfg := configWithJobs(t, f, f.blobs, jobs)
	cfg.MaxStateBytes = 1 << 20
	svc, err := workspace.NewServiceWithClaims(cfg, f.claims)
	if err != nil {
		t.Fatal(err)
	}
	base := currentID(t, f)
	before := len(listStateBlobs(t, f.blobs, f.ws.ID))
	reader := newFirstReadHook(strings.NewReader(bodyState), func() {
		if scenario == "job and claim" {
			endClaimOfJobA(ctx, t, f)
		}
		jobs[0].Ended = true
	})
	err = write(ctx, t.Context(), svc, f.ws.ID, reader)
	if !reader.started {
		t.Fatal("the service did not read the body")
	}
	endClaim := scenario == "job and claim"
	if errors.Is(err, workspace.ErrClaimEnded) != endClaim ||
		errors.Is(err, identity.ErrDenied) == endClaim {
		t.Fatalf("write: %v, want claim ended %t", err, endClaim)
	}
	checkRefusedWhole(t, f, base, before, name)
}

func checkRefusedWhole(t *testing.T, f fixture, base workspace.StateVersionID, before int, route string) {
	t.Helper()
	w, err := f.svc.GetByID(t.Context(), f.ws.ID)
	if err != nil || w.Lock.ID == "" || currentID(t, f) != base {
		t.Fatalf("refusal changed lock or current state: %v", err)
	}
	if got := len(listStateBlobs(t, f.blobs, f.ws.ID)); got != before {
		t.Fatalf("blob count %d -> %d", before, got)
	}
	if route == "stream" && pendingCount(f.store) != 0 {
		t.Fatal("stream placeholder still pending")
	}
}

func TestWholeRejectedCommitCleanup(t *testing.T) {
	t.Parallel()
	for name, write := range wholeWriters() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := wholeFixture(t, strictBase())
			ctx := asJob(t.Context(), "job-a")
			before := len(listStateBlobs(t, f.blobs, f.ws.ID))
			base := currentID(t, f)
			f.store.failTouch = workspace.ErrJobWrite
			err := write(ctx, t.Context(), f.svc, f.ws.ID, strings.NewReader(bodyState))
			if !errors.Is(err, workspace.ErrJobWrite) {
				t.Fatalf("commit = %v, want ErrJobWrite", err)
			}
			checkRefusedWhole(t, f, base, before, name)
		})
	}
}

// TestWholeParentChangesAtCommit moves the parent after the caller reads
// it. A competing commit advances the serial from 7 to 8 before 9 lands.
func TestWholeParentChangesAtCommit(t *testing.T) {
	t.Parallel()
	for name, write := range wholeWriters() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := wholeFixture(t, strictBase())
			// A competing replica shares the stores, but has its own lock
			// stripes. Reentering the first service can lock the same
			// stripe for the outer upload and the inner declare.
			peer := f
			cfg := configWithJobs(t, f, f.blobs, jobwritestest.AnyJob[workspace.ID]{})
			cfg.MaxStateBytes = 1 << 20
			svc, serviceErr := workspace.NewServiceWithClaims(cfg, f.claims)
			if serviceErr != nil {
				t.Fatal(serviceErr)
			}
			peer.svc = svc
			ctx := asJob(t.Context(), "job-a")
			before := len(listStateBlobs(t, f.blobs, f.ws.ID))
			var other workspace.StateVersionID
			f.store.beforeFinalize = func(workspace.StateVersion) {
				f.store.beforeFinalize = nil
				if err := streamWhole(ctx, peer, wholeDoc(strictUpload(), 8)); err != nil {
					t.Fatalf("competing commit: %v", err)
				}
				cur, err := f.svc.Current(ctx, f.ws.ID)
				if err != nil {
					t.Fatal(err)
				}
				other = cur.ID
			}
			err := write(ctx, t.Context(), f.svc, f.ws.ID, strings.NewReader(bodyState))
			if !errors.Is(err, workspace.ErrConcurrentModification) {
				t.Fatalf("commit = %v, want parent conflict", err)
			}
			checkRefusedWhole(t, f, other, before+1, name)
		})
	}
}

// TestWholeStreamOverlappingRetry simulates two replicas that admitted
// writes against the same parent. The first commit wins during the body.
func TestWholeStreamOverlappingRetry(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		body   string
		winner int64
		want   error
	}{
		"same":          {bodyState, 1, nil},
		"different":     {bodyState + " ", 1, workspace.ErrConcurrentModification},
		"other attempt": {bodyState, 2, workspace.ErrConcurrentModification},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testOverlap(t, tc.body, identity.NewJobAttempt("op-1", tc.winner), tc.want)
		})
	}
}

func testOverlap(t *testing.T, body string, winner identity.JobAttempt, want error) {
	t.Helper()
	f := wholeFixture(t, strictBase())
	first := asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 1))
	competing := asAttempt(t.Context(), "job-a", winner)
	reader := newFirstReadHook(strings.NewReader(body), func() {
		if err := streamState(competing, t.Context(), f.svc, f.ws.ID, strings.NewReader(bodyState)); err != nil {
			t.Fatalf("first commit: %v", err)
		}
	})
	err := streamState(first, t.Context(), f.svc, f.ws.ID, reader)
	if !errors.Is(err, want) {
		t.Fatalf("overlapping write = %v, want %v", err, want)
	}
	current := currentOf(t, f)
	touches := claimTouches(t, f, f.ws.ID)
	if !reader.started || pendingCount(f.store) != 0 || len(touches) != 1 || touches[0].Version != current.ID ||
		current.Attempt() != winner || readBody(t, f, current) != bodyState {
		t.Fatal("overlap changed the winning write or left a pending version")
	}
}

func TestWholeDeclareEncryptedJumpAndRetry(t *testing.T) {
	t.Parallel()
	f := wholeFixture(t, strictBase())
	ctx := asJob(t.Context(), "job-a")
	const body = `{"serial":43,"lineage":"l1","meta":{"key":"x"},"encrypted_data":"c2VjcmV0","encryption_version":"v0"}`
	pending, err := f.svc.BeginState(ctx, f.ws.ID, "alice", newState("l1", 43, body), authority(forcedOnly(), nil))
	if err != nil {
		t.Fatal(err)
	}
	upload := func(content string) (workspace.StateVersion, error) {
		return f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(content))
	}
	first, err := upload(body)
	if err != nil || first.Serial != 43 || len(first.Outputs) != 0 || readBody(t, f, first) != body {
		t.Fatalf("encrypted upload at serial %d: %v", first.Serial, err)
	}
	retry, err := upload(body)
	if err != nil || retry.ID != first.ID || retry.Received != first.Received {
		t.Fatalf("retry of %s: %v", first.ID, err)
	}
	if _, err = upload(body + " "); err == nil {
		t.Fatal("different bytes received the first receipt")
	}
}

func TestWholeRetryWithWrongParent(t *testing.T) {
	t.Parallel()
	f := wholeFixture(t, strictBase())
	ctx := asJob(t.Context(), "job-a")
	before := currentID(t, f)
	if err := streamState(ctx, t.Context(), f.svc, f.ws.ID, strings.NewReader(bodyState)); err != nil {
		t.Fatal(err)
	}
	w, err := f.svc.GetByID(ctx, f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.WriteState(
		ctx,
		w.ID,
		workspace.StreamInput{Holder: "alice", LockID: w.Lock.ID, MD5: "", ExpectCurrent: &before},
		streamAuthority(namespace.Overrides{Forced: false, Unlocked: false}, nil),
		strings.NewReader(bodyState),
	)
	if !errors.Is(err, workspace.ErrConcurrentModification) {
		t.Fatalf("explicit stale parent = %v, want conflict", err)
	}
}
