package workspace_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Members of the state documents of the strict upload tests.
const (
	strictProvider = `"provider":"provider[\"registry.opentofu.org/hashicorp/null\"]"`
	strictA0       = `{"mode":"managed","type":"null_resource","name":"a",` + strictProvider +
		`,"instances":[{"schema_version":0,"attributes":{"id":"a0"}}]}`
	strictB0 = `{"mode":"managed","type":"null_resource","name":"b",` + strictProvider +
		`,"instances":[{"schema_version":0,"status":"tainted","attributes":{"id":"b0"}}]}`
	strictD0 = `{"mode":"data","type":"null_data_source","name":"d",` + strictProvider +
		`,"instances":[{"schema_version":0,"attributes":{"id":"d0"}}]}`
	strictOutputs = `{"x":{"value":"0","type":"string"}}`
)

// strictState returns a state document.
func strictState(lineage, outputs string, resources ...string) string {
	return `{"version":4,"serial":7,"lineage":"` + lineage + `","outputs":` + outputs +
		`,"resources":[` + strings.Join(resources, ",") + `]}`
}

// strictBase is the state that the strict claim of job-a names as its base.
func strictBase() string { return strictState("l1", strictOutputs, strictA0, strictB0, strictD0) }

// strictUpload is an upload of job-a that changes the claimed instance, the
// data resource and the output.
func strictUpload() string {
	return strictState("l1", strings.Replace(strictOutputs, `"0"`, `"1"`, 1),
		strings.Replace(strictA0, "a0", "a1", 1), strictB0, strings.Replace(strictD0, "d0", "d1", 1))
}

// strictFixture returns a workspace that alice holds, with the state base and
// the strict claim of job-a on null_resource.a.
func strictFixture(t *testing.T, base string) (fixture, workspace.StateVersion) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)

	if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	if err := f.push(t, newState("l1", 7, base), base); err != nil {
		t.Fatalf("push base: %v", err)
	}

	stored := currentOf(t, f)

	if _, err := f.svc.Unlock(t.Context(), f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}

	planned := plannedJob{plans: planAnswer("pln-1", true, nil), job: "job-a"}
	if err := tryRegister(t, f, planned, stored.ID); err != nil {
		t.Fatalf("register the strict claim: %v", err)
	}

	if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}

	return f, stored
}

// currentOf returns the current state version of the workspace of f.
func currentOf(t *testing.T, f fixture) workspace.StateVersion {
	t.Helper()

	cur, err := f.svc.Current(t.Context(), f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}

	return cur
}

// uploadStrict declares content as a version of job-a and uploads it.
func uploadStrict(t *testing.T, f fixture, content string) (workspace.StateVersion, workspace.StateVersionID, error) {
	t.Helper()

	ctx := asLockedJob(t.Context(), t, f, "job-a")

	serial := currentOf(t, f).Serial + 1
	content = strings.Replace(content, `"serial":7`, `"serial":`+strconv.FormatInt(serial, 10), 1)

	pending, err := f.svc.BeginState(ctx, f.ws.ID, "alice",
		newState("l1", serial, content), authority(forcedOnly(), nil))
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	sv, err := f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(content))

	return sv, pending.Version.ID, err
}

// wantState fails the test unless the stored document of sv equals want, with
// the serial of sv.
func wantState(t *testing.T, f fixture, sv workspace.StateVersion, want string) {
	t.Helper()

	var got, expected map[string]any
	if err := json.Unmarshal([]byte(readBody(t, f, sv)), &got); err != nil {
		t.Fatal(err)
	}

	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}

	expected["serial"] = float64(sv.Serial)

	gotText, wantText := mustJSON(t, got), mustJSON(t, expected)
	if gotText != wantText {
		t.Fatalf("stored state\n%s\nwant\n%s", gotText, wantText)
	}
}

// mustJSON returns the canonical JSON of v.
func mustJSON(t *testing.T, v any) string {
	t.Helper()

	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

// TestStrictUploadCommitsTheDocument proves that the upload of a strict claim
// commits its data resources and its outputs with its instances, gets the next
// serial of the server, and touches every address. A second upload of the same
// apply replaces the first one.
func TestStrictUploadCommitsTheDocument(t *testing.T) {
	t.Parallel()

	f, base := strictFixture(t, strictBase())

	first, _, err := uploadStrict(t, f, strictUpload())
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	if first.Serial != base.Serial+1 || currentOf(t, f).ID != first.ID {
		t.Fatalf(
			"version = %s serial %d, want the current version with serial %d",
			first.ID,
			first.Serial,
			base.Serial+1,
		)
	}

	wantState(t, f, first, strictUpload())

	touches := claimTouches(t, f, f.ws.ID)
	if len(touches) != 1 || !touches[0].All || touches[0].Version != first.ID ||
		len(touches[0].Addresses) != 0 {
		t.Fatalf("touches = %+v, want one touch of every address by %s", touches, first.ID)
	}

	// The second upload deletes the claimed instance and adds a data resource.
	last := strictState("l1", `{}`, strictB0, strings.Replace(strictD0, `"name":"d"`, `"name":"e"`, 1))

	second, _, err := uploadStrict(t, f, last)
	if err != nil {
		t.Fatalf("second upload: %v", err)
	}

	if second.Serial != first.Serial+1 {
		t.Fatalf("second serial = %d, want %d", second.Serial, first.Serial+1)
	}

	// The merge keeps the block of a deleted instance, with no instance in it.
	emptied := strings.Replace(strictA0, `[{"schema_version":0,"attributes":{"id":"a0"}}]`, `[]`, 1)
	wantState(t, f, second, strictState("l1", `{}`, strictB0,
		strings.Replace(strictD0, `"name":"d"`, `"name":"e"`, 1), emptied))
}

// TestStrictUploadReplacementInTwoSnapshots deletes the claimed instance in the first
// upload of a strict claim and makes the new one in the second, as a slow replacement
// does.
func TestStrictUploadReplacementInTwoSnapshots(t *testing.T) {
	t.Parallel()

	f, _ := strictFixture(t, strictBase())
	made := strictState("l1", strictOutputs, strings.Replace(strictA0, "a0", "a1", 1), strictB0, strictD0)

	if _, _, err := uploadStrict(t, f, strictState("l1", strictOutputs, strictB0, strictD0)); err != nil {
		t.Fatalf("upload with no instance: %v", err)
	}

	second, _, err := uploadStrict(t, f, made)
	if err != nil {
		t.Fatalf("upload with the new instance: %v", err)
	}

	wantState(t, f, second, made)
}

// TestStrictUploadReplay proves that each upload of a strict claim follows the
// client serial of the last one: the same document again is refused before the
// merge, and a higher serial commits.
func TestStrictUploadReplay(t *testing.T) {
	t.Parallel()

	f, base := strictFixture(t, strictBase())

	first, _, err := uploadStrict(t, f, strictUpload())
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	replay := strings.Replace(strictUpload(), `"serial":7`, `"serial":`+strconv.FormatInt(base.Serial+1, 10), 1)

	_, err = f.svc.BeginState(asLockedJob(t.Context(), t, f, "job-a"), f.ws.ID, "alice",
		newState("l1", base.Serial+1, replay), authority(forcedOnly(), nil))

	stale, ok := errors.AsType[*workspace.StaleClientSerialError](err)
	if !ok || stale.FromBase || stale.Last != base.Serial+1 {
		t.Fatalf("declare of the same serial = %v, want a stale client serial after %d", err, base.Serial+1)
	}

	if got := currentOf(t, f); got.ID != first.ID {
		t.Fatalf("current = %s, want %s", got.ID, first.ID)
	}

	if _, _, err = uploadStrict(t, f, strictUpload()); err != nil {
		t.Fatalf("upload with a higher serial: %v", err)
	}
}

// TestStrictUploadKeepsUnclaimedInstances proves that an instance that the
// claim does not name keeps its stored form when only its private data differs,
// and that an upload with no managed change commits.
func TestStrictUploadKeepsUnclaimedInstances(t *testing.T) {
	t.Parallel()

	f, _ := strictFixture(t, strictBase())
	data := strings.Replace(strictD0, "d0", "d1", 1)

	sv, _, err := uploadStrict(t, f, strictState("l1", strictOutputs,
		strictA0, strings.Replace(strictB0, `"status":"tainted",`, `"status":"tainted","private":"new",`, 1), data))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	wantState(t, f, sv, strictState("l1", strictOutputs, strictA0, strictB0, data))
}

// TestStrictUploadHostile sends uploads that a strict claim does not permit.
// Each is refused and stores nothing.
func TestStrictUploadHostile(t *testing.T) {
	t.Parallel()

	b1 := strings.Replace(strictB0, "b0", "b1", 1)
	noMode := strings.Replace(strictD0, `"mode":"data"`, `"mode":"other"`, 1)
	noName := strings.Replace(strictD0, `"name":"d"`, `"name":""`, 1)
	provider := strings.Replace(strictA0, "hashicorp/null", "evil/null", 1)

	for name, tc := range map[string]struct {
		content string
		want    error
	}{
		"changed instance outside the claim": {
			strictState("l1", strictOutputs, strictA0, b1, strictD0), workspace.ErrOutsideClaim,
		},
		"deleted instance outside the claim": {
			strictState("l1", strictOutputs, strictA0, strictD0), workspace.ErrOutsideClaim,
		},
		"new instance outside the claim": {
			strictState("l1", strictOutputs, strictA0, strictB0, strings.Replace(b1, `"name":"b"`, `"name":"c"`, 1)),
			workspace.ErrOutsideClaim,
		},
		"address two times": {
			strictState("l1", strictOutputs, strictA0, b1, strictB0, strictD0), workspace.ErrInvalidState,
		},
		"unknown mode": {
			strictState("l1", strictOutputs, strictA0, strictB0, noMode), workspace.ErrInvalidState,
		},
		"resource with no name": {
			strictState("l1", strictOutputs, strictA0, strictB0, noName), workspace.ErrInvalidState,
		},
		"another provider": {
			strictState("l1", strictOutputs, provider, strictB0, strictD0), workspace.ErrWholeUnitLocked,
		},
		"another lineage": {
			strictState("l2", strictOutputs, strictA0, strictB0, strictD0), workspace.ErrWholeUnitLocked,
		},
		"encrypted envelope": {
			strings.Replace(strictUpload(), `"serial"`, `"encrypted_data":"x","serial"`, 1), workspace.ErrWholeUnitLocked,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, base := strictFixture(t, strictBase())

			_, pending, err := uploadStrict(t, f, tc.content)
			if !errors.Is(err, tc.want) {
				t.Fatalf("upload = %v, want %v", err, tc.want)
			}

			requireUnchanged(t, f, base, pending)
		})
	}
}

// TestStrictUploadForcedKeepsTheLineage proves that a forced upload of a strict
// claim still has the lineage of the current state.
func TestStrictUploadForcedKeepsTheLineage(t *testing.T) {
	t.Parallel()

	f, base := strictFixture(t, strictBase())
	enableForcedWrite(t.Context(), t, f)

	content := strings.Replace(strictState("l2", strictOutputs, strictA0, strictB0, strictD0),
		`"serial":7`, `"serial":1`, 1)
	in := newState("l2", 1, content)
	in.Force = true

	pending, err := f.svc.BeginState(asLockedJob(t.Context(), t, f, "job-a"), f.ws.ID, "alice", in,
		authority(forcedOnly(), noRecord))
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	_, err = f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(content))
	if !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("forced upload = %v, want ErrWholeUnitLocked", err)
	}

	requireUnchanged(t, f, base, pending.Version.ID)
}

// TestStrictUploadRefusesAnotherCurrent proves that a strict upload is refused
// when a version that its job did not make is current, when the serial of the
// base row is not the serial of its document, and when the claim ended.
func TestStrictUploadRefusesAnotherCurrent(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		change func(t *testing.T, f fixture, base workspace.StateVersion)
		want   error
	}{
		"another current version": {func(t *testing.T, f fixture, _ workspace.StateVersion) {
			t.Helper()

			later, _, err := uploadStrict(t, f, strictUpload())
			if err != nil {
				t.Fatalf("upload: %v", err)
			}

			f.store.mu.Lock()
			defer f.store.mu.Unlock()

			changed := f.store.versions[later.ID]
			changed.Origin.Job = "job-z"
			f.store.versions[later.ID] = changed
		}, workspace.ErrBaseSuperseded},
		"another base serial": {func(_ *testing.T, f fixture, base workspace.StateVersion) {
			f.store.mu.Lock()
			defer f.store.mu.Unlock()

			changed := f.store.versions[base.ID]
			changed.Serial--
			f.store.versions[base.ID] = changed
		}, workspace.ErrBaseSuperseded},
		"ended claim": {func(t *testing.T, f fixture, _ workspace.StateVersion) {
			t.Helper()
			endClaimOfJobA(t.Context(), t, f)
		}, workspace.ErrClaimEnded},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, base := strictFixture(t, strictBase())
			tc.change(t, f, base)
			before := currentOf(t, f)

			_, pending, err := uploadStrict(t, f, strictUpload())
			if !errors.Is(err, tc.want) {
				t.Fatalf("upload = %v, want %v", err, tc.want)
			}

			requireUnchanged(t, f, before, pending)
		})
	}
}

// TestWriteDuringStrictClaim proves that each write that is not under the live
// strict claim is refused, names the claim and its case, and stores nothing.
// The same write passes after the claim ended.
func TestWriteDuringStrictClaim(t *testing.T) {
	t.Parallel()

	content := strictUpload()

	type writeFunc func(ctx context.Context, f fixture, base workspace.StateVersionID) error

	upload := func(ctx context.Context, f fixture, _ workspace.StateVersionID) error {
		return beginAndUpload(ctx, f, content)
	}

	for name, tc := range map[string]struct {
		job   string
		write writeFunc
	}{
		"upload with no job":            {job: "", write: upload},
		"upload of a job with no claim": {job: "job-z", write: upload},
		"streamed write": {job: "", write: func(ctx context.Context, f fixture, _ workspace.StateVersionID) error {
			return streamNextState(ctx, f, content)
		}},
		"restore": {job: "", write: func(ctx context.Context, f fixture, base workspace.StateVersionID) error {
			_, err := f.svc.Restore(ctx, f.ws.ID, base, "alice", restoreTemplate(f.ws))

			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, base := strictFixture(t, strictBase())
			err := tc.write(asLockedJob(t.Context(), t, f, tc.job), f, base.ID)

			held, ok := errors.AsType[*workspace.WholeUnitHeldError](err)
			if !ok || !errors.Is(err, workspace.ErrWholeUnitLocked) || held.Job != "job-a" ||
				held.Case != workspace.StrictDataSource || !strings.HasPrefix(held.Claim, workspace.ClaimIDPrefix) {
				t.Fatalf("write = %v, want the claim of job-a with its case", err)
			}

			if cur := currentOf(t, f); cur.ID != base.ID {
				t.Fatalf("current = %s, want %s", cur.ID, base.ID)
			}

			// A refused strict claim holds nothing after the live one ended.
			refuseStrictClaim(t, f, "job-b", base.ID)
			endClaimOfJobA(t.Context(), t, f)

			if err := tc.write(asLockedJob(t.Context(), t, f, tc.job), f, base.ID); err != nil {
				t.Fatalf("write after the end of the claim: %v", err)
			}
		})
	}
}

// refuseStrictClaim registers a strict claim of job that the live claim refuses.
func refuseStrictClaim(t *testing.T, f fixture, job string, base workspace.StateVersionID) {
	t.Helper()

	// A register needs a workspace that nobody holds.
	if _, err := f.svc.Unlock(t.Context(), f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}

	err := tryRegister(t, f, plannedJob{plans: planAnswer("pln-2", true, nil), job: job}, base)

	overlap, ok := errors.AsType[*workspace.OverlapError](err)
	if !ok || overlap.Refused.StrictCase == workspace.StrictNone {
		t.Fatalf("register of %s = %v, want a stored refusal of a strict claim", job, err)
	}

	if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}
}

// TestStrictJobWriteAfterAnotherVersion proves that the job of the live strict
// claim cannot write over a version that another writer made after the base. The
// force-unlock makes that version.
func TestStrictJobWriteAfterAnotherVersion(t *testing.T) {
	t.Parallel()

	f, base := strictFixture(t, strictBase())

	if _, _, err := f.svc.ForceUnlock(t.Context(), f.ws.ID, "admin", noOverrides(), nil, forceEntry()); err != nil {
		t.Fatalf("force-unlock: %v", err)
	}

	other := currentOf(t, f)
	if other.ID == base.ID {
		t.Fatal("the force-unlock made no version")
	}

	if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	err := streamNextState(asLockedJob(t.Context(), t, f, "job-a"), f, strictUpload())
	if !errors.Is(err, workspace.ErrBaseSuperseded) {
		t.Fatalf("write = %v, want ErrBaseSuperseded", err)
	}

	if cur := currentOf(t, f); cur.ID != other.ID {
		t.Fatalf("current = %s, want %s", cur.ID, other.ID)
	}
}

// TestStrictUploadMembers proves that the upload of a strict claim takes a new
// taint of the claimed instance, and is refused for a new taint of another one.
func TestStrictUploadMembers(t *testing.T) {
	t.Parallel()

	const taint = `"status":"tainted"`

	document := func(a, b string) string {
		return strings.Replace(deposedState(a, b), `"serial":1`, `"serial":7`, 1)
	}
	base := document(instanceObject("a0", ""), instanceObject("b0", ""))

	f, _ := strictFixture(t, base)

	sv, _, err := uploadStrict(t, f, document(withMember(t, "a0", taint), instanceObject("b0", "")))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	if got := instanceOf(t, readBody(t, f, sv), "a")["status"]; got != "tainted" {
		t.Fatalf("status of the claimed instance = %v, want tainted", got)
	}

	f, _ = strictFixture(t, base)

	_, _, err = uploadStrict(t, f, document(instanceObject("a1", ""), withMember(t, "b0", taint)))
	if !errors.Is(err, workspace.ErrOutsideClaim) {
		t.Fatalf("upload = %v, want ErrOutsideClaim", err)
	}
}

// TestStrictUploadKeepsEachObject proves that the upload of a strict claim stores
// each object of an instance: the new object of a claimed instance next to the
// deposed one, whose destroy failed, and both objects of an instance outside the
// claim. A lost object is a real resource that no state holds.
func TestStrictUploadKeepsEachObject(t *testing.T) {
	t.Parallel()

	b := instanceObject("b0", "") + "," + instanceObject("b-old", "0000000b")
	document := func(a string) string {
		return strings.Replace(deposedState(a, b), `"serial":1`, `"serial":7`, 1)
	}

	f, _ := strictFixture(t, document(instanceObject("a0", "")))

	sv, _, err := uploadStrict(t, f, document(instanceObject("a1", "")+","+instanceObject("a0", "0000000a")))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	want := []string{"a//a1", "a/0000000a/a0", "b//b0", "b/0000000b/b-old"}
	if got := objectIDs(t, readBody(t, f, sv)); !slices.Equal(got, want) {
		t.Fatalf("objects = %v, want %v", got, want)
	}
}

// TestStrictJobWritesItsOwnState proves that the job of the live strict claim
// stores its state through a streamed write, as the HTTP backend makes it. The
// second write of one apply passes too.
func TestStrictJobWritesItsOwnState(t *testing.T) {
	t.Parallel()

	f, base := strictFixture(t, strictBase())
	ctx := asLockedJob(t.Context(), t, f, "job-a")

	if err := streamNextState(ctx, f, strictUpload()); err != nil {
		t.Fatalf("write of the job of the claim: %v", err)
	}

	first := currentOf(t, f)
	if first.ID == base.ID || !strings.Contains(readBody(t, f, first), `"a1"`) {
		t.Fatalf("current = %s, want the state of job-a", first.ID)
	}

	if err := streamNextState(ctx, f, strings.Replace(strictUpload(), "a1", "a2", 1)); err != nil {
		t.Fatalf("second write of the job of the claim: %v", err)
	}
}

// beginAndUpload declares content with the job of ctx and uploads it.
func beginAndUpload(ctx context.Context, f fixture, content string) error {
	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		return err
	}

	pending, err := f.svc.BeginState(ctx, f.ws.ID, "alice", newState("l1", cur.Serial+1, content),
		authority(forcedOnly(), nil))
	if err != nil {
		return err
	}

	_, err = f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(content))

	return err
}

// streamNextState streams content with the next serial under the lock of alice.
func streamNextState(ctx context.Context, f fixture, content string) error {
	w, err := f.svc.GetByID(ctx, f.ws.ID)
	if err != nil {
		return err
	}

	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		return err
	}

	content = strings.Replace(content, `"serial":7`, `"serial":`+strconv.FormatInt(cur.Serial+1, 10), 1)

	_, err = f.svc.WriteState(ctx, f.ws.ID,
		workspace.StreamInput{Holder: "alice", LockID: w.Lock.ID, MD5: "", ExpectCurrent: nil},
		streamAuthority(forcedOnly(), nil), strings.NewReader(content))

	return err
}
