package servertest_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
)

// TestStoredTokensOfOneSubjectShareNoLock proves that the lock of a workspace
// binds to the stored access token that took it. Two tokens of one principal
// take part: token A locks, declares state and unlocks. Token B has the same
// subject, so the domain accepts its state write under the lock of A, but the
// lock does not name B, so the write of B runs the full state-write guard and
// pays more round trips than the write of A. B gets 409 on an unlock, and the
// refusal writes a denied audit entry.
func TestStoredTokensOfOneSubjectShareNoLock(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceRequest, dustpan.WithPublicURL("https://dustpan.example.com"))
	h.workspace = h.createWorkspace("web")

	tokens := h.storedTokens()
	tokenA, tokenB := tokens[0], tokens[1]

	h.token = tokenA
	h.lock()

	tripsA := h.declareTrips(1)

	h.token = tokenB

	h.call(http.MethodPost, "/api/v2/workspaces/"+h.workspace+"/actions/unlock", "", http.StatusConflict)

	tripsB := h.declareTrips(2)
	if tripsB <= tripsA {
		t.Fatalf("round trips of the state write of B = %d, of A = %d, want B to pay the full guard", tripsB, tripsA)
	}

	// The lock stays with A, and A can unlock it.
	h.token = tokenA
	h.unlock()

	var trail deniedTrail

	h.token = ""
	h.decode(h.call(http.MethodGet, "/api/audit/entries?organization=acme", "", http.StatusOK), &trail)

	denied := 0

	for _, e := range trail.Entries {
		if e.Action == "unit:write" && e.Outcome == "denied" &&
			strings.HasPrefix(e.Reason, "the lock was taken with another token or job") {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("denied unlock entries = %d in %+v, want 1", denied, trail.Entries)
	}
}

// deniedTrail is the part of the audit list that the test reads.
type deniedTrail struct {
	Entries []deniedEntry `json:"entries"`
}

// deniedEntry is one entry of the audit list.
type deniedEntry struct {
	Action  string `json:"action"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

// declareTrips declares the state version serial with the current token and
// returns the round trips of that one request.
func (h *rtHarness) declareTrips(serial int) int {
	h.t.Helper()

	sums := stateSums()

	h.measure(func() {
		h.call(http.MethodPost, "/api/v2/workspaces/"+h.workspace+"/state-versions",
			`{"data":{"attributes":{"serial":`+strconv.Itoa(serial)+`,"lineage":"round-trips","md5":"`+
				sums[serial-1]+`"}}}`, http.StatusCreated)
	})

	return len(withoutTimerReads(withoutPrepares(h.trips)))
}
