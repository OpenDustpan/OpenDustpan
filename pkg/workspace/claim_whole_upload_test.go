package workspace_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/wholeclaim"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// wholeDocument is a state document with its serial and lineage.
type wholeDocument struct {
	content string
	lineage string
	serial  int64
}

// wholeDoc returns the document content, which has the serial 7, with the serial.
func wholeDoc(content string, serial int64) wholeDocument {
	return wholeDocument{content: atSerial(content, serial), lineage: "l1", serial: serial}
}

// wholeFixture returns a workspace that alice holds and that the server claimed for
// job-a. An empty base makes a workspace with no state.
func wholeFixture(t *testing.T, base string) fixture {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	req := wholeclaim.Request{
		JobID: "job-a", PlanID: claimplantest.ManagedID("job-a"), Base: "", NoState: true, At: *f.now,
	}

	if base != "" {
		lockForApply(t, f)

		if err := f.push(t, newState("l1", 7, base), base); err != nil {
			t.Fatalf("push base: %v", err)
		}

		if _, err := f.svc.Unlock(t.Context(), f.ws.ID, "alice"); err != nil {
			t.Fatalf("unlock: %v", err)
		}

		req.Base, req.NoState = currentOf(t, f).ID, false
	}

	fence := namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}

	err := f.claims.WithClaims(t.Context(), f.ws.ID, fence, func(tx workspace.ClaimTx) error {
		_, takeErr := wholeclaim.Take(t.Context(), tx, req)

		return takeErr
	})
	if err != nil {
		t.Fatalf("take the whole workspace: %v", err)
	}

	lockForApply(t, f)
	setJobLock(f, "job-a")

	return f
}

// lockForApply takes the workspace lock for alice, as the CLI does.
func lockForApply(t *testing.T, f fixture) {
	t.Helper()

	if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
}

// uploadAs declares and uploads the document with the job and the attempt of ctx.
func uploadAs(ctx context.Context, f fixture, doc wholeDocument) (workspace.StateVersion, error) {
	pending, err := f.svc.BeginState(ctx, f.ws.ID, "alice", newState(doc.lineage, doc.serial, doc.content),
		authority(forcedOnly(), nil))
	if err != nil {
		return workspace.StateVersion{}, err
	}

	return f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(doc.content))
}

// currentID returns the ID of the current version, or empty for no state.
func currentID(t *testing.T, f fixture) workspace.StateVersionID {
	t.Helper()

	cur, err := f.svc.Current(t.Context(), f.ws.ID)
	if errors.Is(err, workspace.ErrNoState) {
		return ""
	}

	if err != nil {
		t.Fatalf("current: %v", err)
	}

	return cur.ID
}

// TestWholeUploadStoresEachChange proves that the upload of the job that holds the
// claim of the whole workspace commits the exact bytes of the job, for each kind of
// change that another claim refuses, and touches every address.
func TestWholeUploadStoresEachChange(t *testing.T) {
	t.Parallel()

	provider := strings.Replace(strictA0, "hashicorp/null", "example/null", 1)
	replaced := strings.Replace(strictA0, "a0", "a1", 1)

	for name, content := range map[string]string{
		"output": strictState("l1", `{"y":{"value":"1","type":"string"}}`, strictA0, strictB0, strictD0),
		"data source": strictState("l1", strictOutputs, strictA0, strictB0,
			strings.Replace(strictD0, "d0", "d1", 1)),
		"new data source": strictState("l1", strictOutputs, strictA0, strictB0, strictD0,
			strings.Replace(strictD0, `"name":"d"`, `"name":"e"`, 1)),
		"replacement":      strictState("l1", strictOutputs, replaced, strictB0, strictD0),
		"delete":           strictState("l1", strictOutputs, strictB0, strictD0),
		"delete of all":    strictState("l1", `{}`),
		"another provider": strictState("l1", strictOutputs, provider, strictB0, strictD0),
		"encrypted state": `{"serial":7,"lineage":"l1","meta":{"key":"x"},"encrypted_data":"c2VjcmV0",` +
			`"encryption_version":"v0"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := wholeFixture(t, strictBase())
			doc := wholeDoc(content, 8)

			sv, err := uploadAs(asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 1)), f, doc)
			if err != nil {
				t.Fatalf("upload: %v", err)
			}

			cur := currentOf(t, f)
			if cur.ID != sv.ID || cur.Serial != 8 || cur.Lineage != "l1" {
				t.Fatalf("current = %s serial %d lineage %s, want %s", cur.ID, cur.Serial, cur.Lineage, sv.ID)
			}

			if got := readBody(t, f, cur); got != doc.content {
				t.Fatalf("stored bytes = %s, want %s", got, doc.content)
			}

			touches := claimTouches(t, f, f.ws.ID)
			if len(touches) != 1 || !touches[0].All || touches[0].Version != sv.ID {
				t.Fatalf("touches = %+v, want one touch of every address by %s", touches, sv.ID)
			}
		})
	}
}

// TestWholeUploadOverEncryptedState proves that a job can replace a state that the
// client encrypted.
func TestWholeUploadOverEncryptedState(t *testing.T) {
	t.Parallel()

	encrypted := `{"serial":7,"lineage":"l1","meta":{"key":"x"},"encrypted_data":"c2VjcmV0","encryption_version":"v0"}`
	f := wholeFixture(t, encrypted)

	doc := wholeDoc(strings.Replace(encrypted, "c2VjcmV0", "b3RoZXI=", 1), 8)
	if _, err := uploadAs(asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 1)), f, doc); err != nil {
		t.Fatalf("upload: %v", err)
	}

	if got := readBody(t, f, currentOf(t, f)); got != doc.content {
		t.Fatalf("stored bytes = %s, want %s", got, doc.content)
	}
}

// TestWholeUploadWithNoState proves the first apply of a workspace, in both ways that
// a client writes state, and the second snapshot of the same apply.
func TestWholeUploadWithNoState(t *testing.T) {
	t.Parallel()

	for name, write := range map[string]func(ctx context.Context, f fixture, doc wholeDocument) error{
		"upload": func(ctx context.Context, f fixture, doc wholeDocument) error {
			_, err := uploadAs(ctx, f, doc)

			return err
		},
		"streamed write": streamWhole,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := wholeFixture(t, "")
			ctx := asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 1))

			if _, err := f.svc.ReadStateForClaim(ctx, f.ws.ID, "job-a"); !errors.Is(err, workspace.ErrNoState) {
				t.Fatalf("read with no state = %v, want ErrNoState", err)
			}

			for serial := int64(1); serial <= 2; serial++ {
				if err := write(ctx, f, wholeDoc(strictBase(), serial)); err != nil {
					t.Fatalf("write %d: %v", serial, err)
				}
			}

			read, err := f.svc.ReadStateForClaim(ctx, f.ws.ID, "job-a")
			if err != nil || read.Serial != 2 || read.ID != currentID(t, f) {
				t.Fatalf("read after the writes = %s serial %d, %v; want the last write", read.ID, read.Serial, err)
			}
		})
	}
}

// streamWhole streams the document under the lock of alice, as the HTTP backend does.
func streamWhole(ctx context.Context, f fixture, doc wholeDocument) error {
	w, err := f.svc.GetByID(ctx, f.ws.ID)
	if err != nil {
		return err
	}

	_, err = f.svc.WriteState(ctx, f.ws.ID,
		workspace.StreamInput{Holder: "alice", LockID: w.Lock.ID, MD5: "", ExpectCurrent: nil},
		streamAuthority(forcedOnly(), nil), strings.NewReader(doc.content))

	return err
}

// TestWholeUploadHostile sends writes that the claim of the whole workspace does not
// permit. Each is refused and changes nothing.
func TestWholeUploadHostile(t *testing.T) {
	t.Parallel()

	next := wholeDoc(strictUpload(), 8)
	otherLineage := wholeDoc(strictState("l2", strictOutputs, strictA0), 8)
	hidden := otherLineage
	otherLineage.lineage = "l2"
	hiddenSerial := wholeDoc(strictUpload(), 3)
	hiddenSerial.serial = 8

	for name, tc := range map[string]struct {
		before func(t *testing.T, f fixture)
		ctx    func(ctx context.Context) context.Context
		doc    wholeDocument
		want   error
	}{
		"another job": {nil, func(ctx context.Context) context.Context {
			return asJob(ctx, "job-z")
		}, next, workspace.ErrLockedByOther},
		"no job":                               {nil, func(ctx context.Context) context.Context { return ctx }, next, workspace.ErrLockedByOther},
		"another lineage in the document only": {nil, nil, hidden, workspace.ErrInvalidState},
		"another serial in the document only":  {nil, nil, hiddenSerial, workspace.ErrInvalidState},
		"another lineage":                      {nil, nil, otherLineage, workspace.ErrLineageMismatch},
		"old serial":                           {nil, nil, wholeDoc(strictUpload(), 7), workspace.ErrStaleSerial},
		"no state document":                    {nil, nil, wholeDoc(`[]`, 8), workspace.ErrInvalidState},
		"after the end of the claim": {func(t *testing.T, f fixture) {
			t.Helper()
			endClaimOfJobA(t.Context(), t, f)
		}, nil, next, workspace.ErrClaimEnded},
		"after a version of another attempt": {
			storeAs(identity.NewJobAttempt("op-1", 2)), nil, wholeDoc(strictUpload(), 9), workspace.ErrBaseSuperseded,
		},
		"a write of an unknown attempt": {nil, func(ctx context.Context) context.Context {
			return workspace.WithJob(ctx, "job-a")
		}, wholeDoc(strictUpload(), 9), workspace.ErrJobWrite},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := wholeFixture(t, strictBase())
			if tc.before != nil {
				tc.before(t, f)
			}

			ctx := asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 1))
			if tc.ctx != nil {
				ctx = tc.ctx(t.Context())
			}

			before := currentID(t, f)

			if _, err := uploadAs(ctx, f, tc.doc); !errors.Is(err, tc.want) {
				t.Fatalf("upload = %v, want %v", err, tc.want)
			}

			if got := currentID(t, f); got != before {
				t.Fatalf("current = %s, want %s", got, before)
			}
		})
	}
}

// storeAs stores a version with the serial 8 as an attempt of job-a.
func storeAs(attempt identity.JobAttempt) func(t *testing.T, f fixture) {
	return func(t *testing.T, f fixture) {
		t.Helper()

		if _, err := uploadAs(asAttempt(t.Context(), "job-a", attempt), f, wholeDoc(strictUpload(), 8)); err != nil {
			t.Fatalf("upload of the attempt %q: %v", attempt, err)
		}
	}
}

// TestWholeStreamAfterAnotherAttempt proves that a streamed write has the same rule
// for the attempt as an upload.
func TestWholeStreamAfterAnotherAttempt(t *testing.T) {
	t.Parallel()

	f := wholeFixture(t, strictBase())
	storeAs(identity.NewJobAttempt("op-1", 1))(t, f)

	err := streamWhole(
		asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 2)),
		f,
		wholeDoc(strictUpload(), 9),
	)
	if !errors.Is(err, workspace.ErrBaseSuperseded) {
		t.Fatalf("write of another attempt = %v, want ErrBaseSuperseded", err)
	}

	ctx := asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 1))
	if err := streamWhole(ctx, f, wholeDoc(strictUpload(), 9)); err != nil {
		t.Fatalf("write of the same attempt: %v", err)
	}
}

// TestWholeForcedUpload refuses a job override even with both switches on.
func TestWholeForcedUpload(t *testing.T) {
	t.Parallel()
	for name, doc := range map[string]wholeDocument{
		"serial regression": wholeDoc(strictUpload(), 4),
		"different lineage": {content: atSerial(strictState("l2", strictOutputs, strictA0), 8), serial: 8, lineage: "l2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := wholeFixture(t, strictBase())
			enableForcedWrite(t.Context(), t, f)
			before := currentID(t, f)
			ctx := asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 1))
			in := newState(doc.lineage, doc.serial, doc.content)
			in.Force = true
			pending, err := f.svc.BeginState(ctx, f.ws.ID, "alice", in, authority(forcedOnly(), noRecord))
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(doc.content))
			if !errors.Is(err, workspace.ErrJobWrite) || currentID(t, f) != before {
				t.Fatalf("forced upload = %v, want ErrJobWrite and no change", err)
			}
		})
	}
}

// TestWholeReadAfterTakeover keeps an earlier attempt's write out of the
// current state response to a different attempt of the same job.
func TestWholeReadAfterTakeover(t *testing.T) {
	t.Parallel()
	f := wholeFixture(t, strictBase())
	storeAs(identity.NewJobAttempt("op-1", 1))(t, f)
	ctx := asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 2))
	got, err := f.svc.ReadStateForClaim(ctx, f.ws.ID, "job-a")
	if !errors.Is(err, workspace.ErrBaseSuperseded) || got.ID != "" {
		t.Fatalf("read = %s, %v, want no state and ErrBaseSuperseded", got.ID, err)
	}
}

// atSerial returns content, which has the serial 7, with the serial.
func atSerial(content string, serial int64) string {
	return strings.Replace(content, `"serial":7`, `"serial":`+strconv.FormatInt(serial, 10), 1)
}

// movedTx is a ClaimTx that reports base as the current version, as if another
// version came after the claim.
type movedTx struct {
	workspace.ClaimTx

	base workspace.StateVersionID
}

func (m movedTx) CurrentVersion(context.Context) (workspace.StateVersionID, workspace.ClientEncrypted, error) {
	return m.base, workspace.ClientEncryptedNo, nil
}

// TestWholeReadOfAnotherState proves that the job gets no state when the current
// state is not the base of its claim: a version of another writer, or no state.
func TestWholeReadOfAnotherState(t *testing.T) {
	t.Parallel()

	for name, base := range map[string]string{"another version": strictBase(), "no state": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := wholeFixture(t, base)
			endClaimOfJobA(t.Context(), t, f)

			fence := namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}
			if _, err := f.svc.Unlock(t.Context(), f.ws.ID, "alice"); err != nil {
				t.Fatalf("unlock: %v", err)
			}

			err := f.claims.WithClaims(t.Context(), f.ws.ID, fence, func(tx workspace.ClaimTx) error {
				_, takeErr := wholeclaim.Take(t.Context(), movedTx{ClaimTx: tx, base: "sv-gone"}, wholeclaim.Request{
					JobID: "job-a", PlanID: "pln-2", Base: "sv-gone", NoState: false, At: *f.now,
				})

				return takeErr
			})
			if err != nil {
				t.Fatalf("take: %v", err)
			}

			got, err := f.svc.ReadStateForClaim(
				asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 1)),
				f.ws.ID,
				"job-a",
			)
			if !errors.Is(err, workspace.ErrBaseSuperseded) || got.ID != "" {
				t.Fatalf("read = %s, %v; want no version and ErrBaseSuperseded", got.ID, err)
			}
		})
	}
}

// TestWholeStreamClaimEndsAtCommit keeps the HTTP lock but ends the claim
// between admission and the transaction that would publish the new state.
func TestWholeStreamClaimEndsAtCommit(t *testing.T) {
	t.Parallel()
	f := wholeFixture(t, strictBase())
	ctx := asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 1))
	base := currentID(t, f)
	before := listStateBlobs(t, f.blobs, f.ws.ID)
	f.store.beforeFinalize = func(workspace.StateVersion) { endClaimOfJobA(ctx, t, f) }
	err := streamWhole(ctx, f, wholeDoc(strictUpload(), 43))
	if !errors.Is(err, workspace.ErrClaimEnded) || currentID(t, f) != base {
		t.Fatalf("ended claim = %v, want ErrClaimEnded and unchanged current", err)
	}
	if _, readErr := f.svc.ReadStateForClaim(ctx, f.ws.ID, "job-a"); !errors.Is(readErr, workspace.ErrClaimEnded) {
		t.Fatalf("read after claim ended: %v, want ErrClaimEnded", readErr)
	}
	if after := listStateBlobs(t, f.blobs, f.ws.ID); len(after) != len(before) {
		t.Fatalf("blobs after refusal = %v, before %v", after, before)
	}
}

// TestWholeStreamJumpAndRetry proves a jump persists the client's own
// serial and bytes. A retry does not create another version or touch.
func TestWholeStreamJumpAndRetry(t *testing.T) {
	t.Parallel()
	f := wholeFixture(t, strictBase())
	ctx := asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 1))
	doc := wholeDoc(
		`{"serial":7,"lineage":"l1","meta":{"key":"x"},"encrypted_data":"c2VjcmV0","encryption_version":"v0"}`,
		43,
	)
	if err := streamWhole(ctx, f, doc); err != nil {
		t.Fatalf("first write: %v", err)
	}
	cur := currentOf(t, f)
	if cur.Serial != 43 || readBody(t, f, cur) != doc.content || len(cur.Outputs) != 0 {
		t.Fatalf("stored document or serial changed, or exposed outputs at serial %d", cur.Serial)
	}
	if err := streamWhole(ctx, f, doc); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if err := streamWhole(ctx, f, wholeDoc(strictUpload(), 43)); !errors.Is(err, workspace.ErrStaleSerial) {
		t.Fatalf("different body: %v, want stale serial", err)
	}
	touches := claimTouches(t, f, f.ws.ID)
	if len(touches) != 1 || !touches[0].All || touches[0].Version != cur.ID || currentID(t, f) != cur.ID {
		t.Fatalf("touches = %+v, want exactly one whole-workspace touch of %s", touches, cur.ID)
	}
	checkWholeClaimVersion(t, f, cur)
}

func checkWholeClaimVersion(t *testing.T, f fixture, cur workspace.StateVersion) {
	t.Helper()
	ctx := t.Context()
	claims, err := f.claims.ListClaims(ctx, f.ws.ID)
	if err != nil || len(claims) != 1 {
		t.Fatalf("claim list: %v (%d)", err, len(claims))
	}
	last, err := f.store.LatestStateVersionOfClaim(ctx, f.ws.ID, claims[0].ID)
	if err != nil || last.ID != cur.ID {
		t.Fatalf("claim version = %s, %v, want %s", last.ID, err, cur.ID)
	}
}

// TestWholeUnlockedBody proves an override of the workspace lock cannot
// override the checks on the document itself.
func TestWholeUnlockedBody(t *testing.T) {
	t.Parallel()
	f := wholeFixture(t, strictBase())
	ctx := asAttempt(t.Context(), "job-a", identity.NewJobAttempt("op-1", 1))
	if _, err := f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	allow := namespace.Overrides{Unlocked: true, Forced: false}
	if err := f.setNamespaceOverrides(ctx, allow); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetOverrides(ctx, f.ws.ID, allow, switchEntry()); err != nil {
		t.Fatal(err)
	}
	before := listStateBlobs(t, f.blobs, f.ws.ID)
	doc := wholeDoc(strictState("l2", strictOutputs, strictA0), 43)
	pending, err := f.svc.BeginState(ctx, f.ws.ID, "alice", newState("l1", 43, doc.content), authority(allow, noRecord))
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(doc.content))
	if !errors.Is(err, workspace.ErrInvalidState) {
		t.Fatalf("mismatched lineage: %v, want invalid state", err)
	}
	if after := listStateBlobs(t, f.blobs, f.ws.ID); len(after) != len(before) {
		t.Fatalf("blobs after refusal = %v, before %v", after, before)
	}
}

// TestWholeTakeReadsAnUnknownEncryption proves that a claim of the whole workspace
// refuses a workspace whose store does not know whether the client encrypted the state,
// that nothing is stored, and that after the server reads the stored state and records
// the answer the claim succeeds, also for a state that the client encrypted.
func TestWholeTakeReadsAnUnknownEncryption(t *testing.T) {
	t.Parallel()

	const encrypted = `{"serial":7,"lineage":"l1","meta":{"key":"x"},"encrypted_data":"c2VjcmV0","encryption_version":"v0"}`

	for name, tt := range map[string]struct {
		content string
		want    workspace.ClientEncrypted
	}{
		"plain":     {strictBase(), workspace.ClientEncryptedNo},
		"encrypted": {encrypted, workspace.ClientEncryptedYes},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkWholeTakeReadsAnUnknownEncryption(t, tt.content, tt.want)
		})
	}
}

// checkWholeTakeReadsAnUnknownEncryption runs one case of TestWholeTakeReadsAnUnknownEncryption.
func checkWholeTakeReadsAnUnknownEncryption(t *testing.T, content string, want workspace.ClientEncrypted) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	lockForApply(t, f)

	if err := f.push(t, newState("l1", 7, content), content); err != nil {
		t.Fatalf("push base: %v", err)
	}

	if _, err := f.svc.Unlock(t.Context(), f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}

	f.store.forgetEncryption(f.ws.ID)

	cur := currentOf(t, f)
	req := wholeclaim.Request{
		JobID: "job-a", PlanID: claimplantest.ManagedID("job-a"), Base: cur.ID, NoState: false, At: *f.now,
	}
	fence := namespace.Fence{Namespace: f.ws.Ref.Namespace, FailoverVersion: 1}

	take := func(bit workspace.ClientEncrypted) error {
		store := bitClaims{MemoryClaimStore: f.claims, bit: bit}

		return store.WithClaims(t.Context(), f.ws.ID, fence, func(tx workspace.ClaimTx) error {
			_, err := wholeclaim.Take(t.Context(), tx, req)

			return err
		})
	}

	if err := take(workspace.ClientEncryptedUnknown); !errors.Is(err, wholeclaim.ErrEncryptionUnknown) {
		t.Fatalf("take with an unknown bit = %v, want ErrEncryptionUnknown", err)
	}

	claims, err := f.claims.ListClaims(t.Context(), f.ws.ID)
	if err != nil || len(claims) != 0 {
		t.Fatalf("claims after the refusal = %+v, %v; want none", claims, err)
	}

	if err := f.svc.FindClientEncryption(t.Context(), f.ws.ID, fence); err != nil {
		t.Fatalf("FindClientEncryption = %v", err)
	}

	if got := currentOf(t, f).ClientEncrypted; got != want {
		t.Fatalf("stored bit = %d, want %d", got, want)
	}

	if err := take(want); err != nil {
		t.Fatalf("take after the record = %v", err)
	}
}

// bitClaims wraps a memory claim store and reports bit as the client-encryption bit of
// the current state version in each transaction.
type bitClaims struct {
	*workspace.MemoryClaimStore

	bit workspace.ClientEncrypted
}

// WithClaims implements workspace.ClaimStore.
func (b bitClaims) WithClaims(
	ctx context.Context, ws workspace.ID, fence namespace.Fence, fn func(tx workspace.ClaimTx) error,
) error {
	return b.MemoryClaimStore.WithClaims(ctx, ws, fence, func(tx workspace.ClaimTx) error {
		return fn(bitTx{ClaimTx: tx, bit: b.bit})
	})
}

// bitTx reports bit for the current state version.
type bitTx struct {
	workspace.ClaimTx

	bit workspace.ClientEncrypted
}

// CurrentVersion implements workspace.ClaimTx.
func (t bitTx) CurrentVersion(ctx context.Context) (workspace.StateVersionID, workspace.ClientEncrypted, error) {
	id, _, err := t.ClaimTx.CurrentVersion(ctx)

	return id, t.bit, err
}
