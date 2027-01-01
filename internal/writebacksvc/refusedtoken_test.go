package writebacksvc_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
)

// refusedToken returns n refusals of the credential, as after the Git host ended a
// token that the server still keeps.
func refusedToken(n int) []error { return slices.Repeat([]error{forge.ErrAuth}, n) }

// TestDeliverRefusedToken refuses the token of one call. The run opens the
// connection again and calls one more time, and the job gets one commit. A
// second refusal of the same call ends the job.
func TestDeliverRefusedToken(t *testing.T) {
	t.Parallel()

	for _, call := range []string{"Head", "ReadFile", "Commit", "OpenReview"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()

			w := newDelivery(t)
			w.fail[call] = refusedToken(1)
			w.mustDeliver()

			if w.writes != 1 || w.count("Open") != 2 || len(w.waits) != 0 {
				t.Errorf("commits = %d, calls = %v, waits = %v; want 1 commit, 2 opens and no wait",
					w.writes, w.calls, w.waits)
			}

			w = newDelivery(t)
			w.fail[call] = refusedToken(2)
			w.mustFail("connection is not usable")

			if w.count("Open") != 2 {
				t.Errorf("calls = %v, want 2 opens", w.calls)
			}
		})
	}
}

// TestDeliverRefusedTokens refuses the token of the commit and the one of the
// search after it, as when the Git host ends all tokens of an installation. The run
// opens the connection one time for both.
func TestDeliverRefusedTokens(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.fail["Commit"], w.fail["FindCommit"] = refusedToken(1), refusedToken(1)
	w.mustDeliver()

	if w.writes != 1 || w.count("Open") != 2 || w.count("Commit") != 2 {
		t.Errorf("commits = %d, calls = %v; want 1 commit, 2 opens and 2 calls for the commit", w.writes, w.calls)
	}

	// The connection was opened again before the commit, so a refused commit is final.
	w = newDelivery(t)
	w.fail["Head"], w.fail["Commit"] = refusedToken(1), refusedToken(1)
	w.mustFail("connection is not usable")

	if w.count("Commit") != 1 || w.writes != 0 {
		t.Errorf("commits = %d, calls = %v; want 1 call for the commit", w.writes, w.calls)
	}

	// The connection does not open again.
	w = newDelivery(t)
	w.fail["Commit"], w.fail["Open"] = refusedToken(1), []error{nil, forge.ErrConnectionNotFound}
	w.mustFail("")

	if w.count("Commit") != 1 {
		t.Errorf("calls = %v, want 1 call for the commit", w.calls)
	}
}

// TestDeliverRefusedTokenAfterAPush refuses the credential for a push that landed.
// The run looks at the branch before it pushes again, so it finds the commit.
func TestDeliverRefusedTokenAfterAPush(t *testing.T) {
	t.Parallel()

	w := newPush(t)
	w.fail["Commit"] = refusedToken(1)
	w.after["Commit"] = func() {
		c := newPush(t)
		c.mustDeliver()
		w.land(c.commits[mainRef])
	}
	w.mustDeliver()

	if w.count("Commit") != 1 || w.count("FindCommit") == 0 {
		t.Errorf("calls = %v, want a search and no second push", w.calls)
	}
}

// opened is the number of times that the cleanup opened the connection.
func opened(w *world) int {
	return len(slices.DeleteFunc(slices.Clone(w.calls), func(c string) bool { return c != "Open" }))
}

// TestCleanupRefusedToken refuses the token of one call of the cleanup. The look
// opens the connection again and ends the cleanup. A second refusal is final, but
// not for the comment, which the cleanup can leave out.
func TestCleanupRefusedToken(t *testing.T) {
	t.Parallel()

	for _, call := range []string{"FindReview", "FindCommit", "UpsertComment", "CloseReview", "Head", "DeleteBranch"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()

			cleanupWith(t, call, 1, job.CleanupDeleted)

			if call == "UpsertComment" {
				cleanupWith(t, call, 2, job.CleanupDeleted)
			} else {
				cleanupWith(t, call, 2, job.CleanupKept)
			}
		})
	}
}

// cleanupWith refuses the credential of the first n calls of the method call, and
// checks the state of the cleanup after one look with 2 opens.
func cleanupWith(t *testing.T, call string, n int, want job.CleanupState) {
	t.Helper()

	w := newWorld(t)
	w.fail[call] = refusedToken(n)

	if err := w.step(0, 0); err != nil {
		t.Fatalf("the look after %d refusals = %v", n, err)
	}

	if w.job.Cleanup == nil || w.job.Cleanup.State != want || opened(w) != 2 {
		t.Errorf("%d refusals: cleanup = %+v with %d opens, want %s with 2", n, w.job.Cleanup, opened(w), want)
	}
}
