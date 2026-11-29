package run_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/run"
)

// testClaim is the claim key of the job "job-1" and the phase "plan".
const testClaim = "job-1.plan"

// goodState returns a valid step state with the name name.
func goodState(name string) run.StepState {
	// A fixed time: the test does not read the wall clock.
	stateTime := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)

	return run.StepState{
		Claim: testClaim, Name: name, State: run.StepDone, ExitCode: 0, StartedAt: stateTime, FinishedAt: stateTime,
		LogChunks: 0, LogSHA256: "", NextLogSeq: 0, Pid: 0, PidStart: "", Reported: false,
	}
}

// writeStateFile writes data as the state file name in dir, as a hostile
// process on the host could.
func writeStateFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("close root: %v", err)
		}
	}()

	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := root.WriteFile(name, data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// TestStepStateRefusesHostileStepID sends step names that job.ValidStepName
// refuses straight to the store: the ID check alone must refuse each one with
// ErrStepID, and no file is touched.
func TestStepStateRefusesHostileStepID(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	dir := filepath.Join(parent, "state")

	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	store := newStore(t, dir)

	names := []string{
		"../x", "a/b", "/etc/passwd", "", "..", "Foo", "foo_bar", "-a", "a-", strings.Repeat("a", 64),
	}

	for _, name := range names {
		if err := store.Save(goodState(name)); !errors.Is(err, run.ErrStepID) {
			t.Errorf("Save(%q) = %v, want ErrStepID", name, err)
		}

		if _, err := store.Load(testClaim, name); !errors.Is(err, run.ErrStepID) {
			t.Errorf("Load(%q) = %v, want ErrStepID", name, err)
		}

		if err := store.Remove(testClaim, name); !errors.Is(err, run.ErrStepID) {
			t.Errorf("Remove(%q) = %v, want ErrStepID", name, err)
		}
	}

	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 1 {
		t.Errorf("parent = %v, %v; want only the state directory", entries, err)
	}

	if _, err := os.Stat(filepath.Join(dir, testClaim)); err == nil {
		t.Error("a refused name made the claim directory")
	}
}

// TestStepStateRefusesHostileClaim sends claim keys with a path straight to
// the store and to ClaimKey, as if the check of the caller failed.
func TestStepStateRefusesHostileClaim(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	state := filepath.Join(parent, "state")

	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}

	store := newStore(t, state)

	for _, claim := range []string{"../escape", "a/b.plan", "", "..", ".plan", "job-1", "job-1.", "job.1.plan"} {
		st := goodState("ok")
		st.Claim = claim

		if err := store.Save(st); !errors.Is(err, run.ErrStepStateClaim) {
			t.Errorf("Save(%q) = %v, want ErrStepStateClaim", claim, err)
		}

		if _, err := store.Load(claim, "ok"); !errors.Is(err, run.ErrStepStateClaim) {
			t.Errorf("Load(%q) = %v, want ErrStepStateClaim", claim, err)
		}

		if err := store.Remove(claim, "ok"); !errors.Is(err, run.ErrStepStateClaim) {
			t.Errorf("Remove(%q) = %v, want ErrStepStateClaim", claim, err)
		}
	}

	if _, err := os.Stat(parent + "/escape"); err == nil {
		t.Fatal("a hostile claim made a directory outside the store")
	}

	parts := []struct{ job, phase string }{
		{"../x", "plan"}, {"job-1", "../x"}, {"", "plan"}, {"job-1", ""}, {"job.1", "plan"}, {"job-1", "pl an"},
	}
	for _, p := range parts {
		if key, err := run.ClaimKey(p.job, p.phase); !errors.Is(err, run.ErrStepStateClaim) || key != "" {
			t.Errorf("ClaimKey(%q, %q) = %q, %v; want ErrStepStateClaim", p.job, p.phase, key, err)
		}
	}

	if key, err := run.ClaimKey("job-1", "plan"); err != nil || key != testClaim {
		t.Errorf("ClaimKey = %q, %v; want %q", key, err, testClaim)
	}
}

// TestStepStateRefusesALongClaimPart sends a job ID and a phase of 129
// bytes, one byte above the limit of a claim part, straight to the store and
// to ClaimKey. Each character is valid, so only the length check refuses them.
func TestStepStateRefusesALongClaimPart(t *testing.T) {
	t.Parallel()

	store := newStore(t, t.TempDir())
	long := strings.Repeat("a", 129)

	for _, claim := range []string{long + ".plan", "job-1." + long} {
		st := goodState("ok")
		st.Claim = claim

		if err := store.Save(st); !errors.Is(err, run.ErrStepStateClaim) {
			t.Errorf("Save of a claim part of 129 bytes = %v, want ErrStepStateClaim", err)
		}

		if _, err := store.Load(claim, "ok"); !errors.Is(err, run.ErrStepStateClaim) {
			t.Errorf("Load of a claim part of 129 bytes = %v, want ErrStepStateClaim", err)
		}

		if err := store.Remove(claim, "ok"); !errors.Is(err, run.ErrStepStateClaim) {
			t.Errorf("Remove of a claim part of 129 bytes = %v, want ErrStepStateClaim", err)
		}
	}

	for _, p := range []struct{ job, phase string }{{long, "plan"}, {"job-1", long}} {
		if key, err := run.ClaimKey(p.job, p.phase); !errors.Is(err, run.ErrStepStateClaim) || key != "" {
			t.Errorf("ClaimKey of a part of 129 bytes = %q, %v; want ErrStepStateClaim", key, err)
		}
	}
}

// TestStepStateKeepsClaimsApart checks that the state of a step of one claim
// is not the state of the step with the same name in another claim.
func TestStepStateKeepsClaimsApart(t *testing.T) {
	t.Parallel()

	store := newStore(t, t.TempDir())

	if err := store.Save(goodState("ok")); err != nil {
		t.Fatalf("Save: %v", err)
	}

	if _, err := store.Load("job-2.plan", "ok"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load of another claim = %v, want os.ErrNotExist", err)
	}
}

// TestStepStateRefusesUnknownState checks that the store fails closed on a
// state that it does not know.
func TestStepStateRefusesUnknownState(t *testing.T) {
	t.Parallel()

	bad := goodState("ok")
	bad.State = "paused"

	if err := newStore(t, t.TempDir()).Save(bad); !errors.Is(err, run.ErrStepStateInvalid) {
		t.Fatalf("Save = %v, want ErrStepStateInvalid", err)
	}

	bad = goodState("ok")
	bad.Pid = -1

	if err := newStore(t, t.TempDir()).Save(bad); !errors.Is(err, run.ErrStepStateInvalid) {
		t.Fatalf("Save of a negative process ID = %v, want ErrStepStateInvalid", err)
	}

	bad = goodState("ok")
	bad.PidStart = "../x/1"

	if err := newStore(t, t.TempDir()).Save(bad); !errors.Is(err, run.ErrStepStateInvalid) {
		t.Fatalf("Save of a hostile start identity = %v, want ErrStepStateInvalid", err)
	}
}

// TestStepStateRefusesHostileFile checks that the store fails closed on a
// state file that another step or claim owns, that is not one JSON object of
// the known fields, or that is too large.
func TestStepStateRefusesHostileFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := newStore(t, dir)

	if err := store.Save(goodState("other")); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// A valid state object, padded with spaces to one byte over 64 KiB: only
	// the size limit refuses it. The same object with no padding loads.
	const valid = `{"claim":"job-1.plan","name":"ok","state":"done"}`

	writeStateFile(t, dir, testClaim+"/ok.json", []byte(valid))

	if _, err := store.Load(testClaim, "ok"); err != nil {
		t.Fatalf("Load of the valid object = %v, want nil", err)
	}

	tooLarge := []byte(valid + strings.Repeat(" ", 64<<10+1-len(valid)))

	cases := map[string][]byte{
		"not JSON":        []byte("{"),
		"too large":       tooLarge,
		"another step":    []byte(`{"claim":"job-1.plan","name":"other","state":"done"}`),
		"another claim":   []byte(`{"claim":"job-2.plan","name":"ok","state":"done"}`),
		"not an object":   []byte(`[]`),
		"unknown field":   []byte(`{"claim":"job-1.plan","name":"ok","state":"done","shell":"sh"}`),
		"two objects":     []byte(`{"claim":"job-1.plan","name":"ok","state":"done"} {}`),
		"negative pid":    []byte(`{"claim":"job-1.plan","name":"ok","state":"running","pid":-1}`),
		"empty file body": nil,
		"pid start path":  []byte(`{"claim":"job-1.plan","name":"ok","state":"running","pid":1,"pidStart":"../x/1"}`),
		"pid start text":  []byte(`{"claim":"job-1.plan","name":"ok","state":"running","pid":1,"pidStart":"abc/1 2"}`),
		"pid start parts": []byte(`{"claim":"job-1.plan","name":"ok","state":"running","pid":1,"pidStart":"abc"}`),
		// A boot ID of 37 characters is one above the limit; each character
		// is valid.
		"pid start long boot": []byte(`{"claim":"job-1.plan","name":"ok","state":"running","pid":1,"pidStart":"` +
			strings.Repeat("a", 37) + `/1"}`),
	}

	for name, data := range cases {
		writeStateFile(t, dir, testClaim+"/ok.json", data)

		if _, err := store.Load(testClaim, "ok"); !errors.Is(err, run.ErrStepStateInvalid) {
			t.Errorf("Load of %s = %v, want ErrStepStateInvalid", name, err)
		}
	}
}

// TestStepStateMissingFile checks that a step with no file wraps
// os.ErrNotExist, so that the launcher starts the step.
func TestStepStateMissingFile(t *testing.T) {
	t.Parallel()

	if _, err := newStore(t, t.TempDir()).Load(testClaim, "ok"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load = %v, want os.ErrNotExist", err)
	}
}
