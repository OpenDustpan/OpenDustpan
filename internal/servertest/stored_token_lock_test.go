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
// take part. Token A locks and declares state. Token B has the same subject,
// but the lock does not name B: B gets 409 on a state declare and on an
// unlock, and the refusal of the declare writes a denied unit:write entry. After a
// force-unlock, B takes a new lock, and the binding follows the new lock: B
// declares, and A gets 409.
func TestStoredTokensOfOneSubjectShareNoLock(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceRequest, dustpan.WithPublicURL("https://dustpan.example.com"))
	h.workspace = h.createWorkspace("web")

	tokens := h.storedTokens()
	tokenA, tokenB := tokens[0], tokens[1]

	h.token = tokenA
	h.lock()
	h.declare(1, http.StatusCreated)

	h.token = tokenB

	if body := h.declare(2, http.StatusConflict); !strings.Contains(body, "is locked by User") {
		t.Fatalf("declare of B under the lock of A = %s, want the lock conflict", body)
	}

	h.call(http.MethodPost, "/api/v2/workspaces/"+h.workspace+"/actions/unlock", "", http.StatusConflict)

	// The bootstrap administrator clears the lock of A. B takes a new lock,
	// which names B.
	h.token = ""
	h.call(http.MethodPost, "/api/v2/workspaces/"+h.workspace+"/actions/force-unlock", "", http.StatusOK)

	h.token = tokenB
	h.lock()
	h.declare(2, http.StatusCreated)

	h.token = tokenA
	h.declare(3, http.StatusConflict)

	h.token = tokenB
	h.unlock()

	var trail deniedTrail

	h.token = ""
	h.decode(h.call(http.MethodGet, "/api/audit/entries?organization=acme", "", http.StatusOK), &trail)

	// The limiter of denied entries writes the first refusal of one subject
	// and action in a window, and counts the others. The first refusal is the
	// declare of B.
	denied := 0

	for _, e := range trail.Entries {
		if e.Action == "unit:write" && e.Outcome == "denied" &&
			strings.HasPrefix(e.Reason, "the lock was taken with another token or job") &&
			strings.HasSuffix(e.Reason, "/state-versions") {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("denied declare entries of the lock binding = %d in %+v, want 1", denied, trail.Entries)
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

// declare declares the state version serial with the current token, checks
// the status, and returns the body of the answer.
func (h *rtHarness) declare(serial, want int) string {
	h.t.Helper()

	sums := stateSums()

	return h.call(http.MethodPost, "/api/v2/workspaces/"+h.workspace+"/state-versions",
		`{"data":{"attributes":{"serial":`+strconv.Itoa(serial)+`,"lineage":"round-trips","md5":"`+
			sums[serial-1]+`"}}}`, want)
}
