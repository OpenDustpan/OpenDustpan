package inventory_test

import (
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
)

// TestBulkLockHeaderFlagsMatchTheHandler proves that the header flags of the
// bulk lock and the bulk unlock match what the handler does with the header.
// Another write of the locks fails until it has a scenario or a place in the
// list of the writes that read no header.
func TestBulkLockHeaderFlagsMatchTheHandler(t *testing.T) {
	t.Parallel()

	probe := func(t *testing.T, f bulkFixture, path, body string) headertest.Probe {
		t.Helper()

		return headertest.Probe{
			ETag: "", Replayed: nil,
			Send: func(headers map[string]string) headertest.Answer {
				pairs := make([]string, 0, 2*len(headers))
				for k, v := range headers {
					pairs = append(pairs, k, v)
				}

				rec := f.post(t, "alice", path, body, pairs...)

				return headertest.Answer{Status: rec.Code, Header: rec.Header(), Body: rec.Body.String()}
			},
		}
	}

	scenarios := map[string]headertest.Scenario{
		"bulkLockUnits": func(t *testing.T) headertest.Probe {
			t.Helper()

			return probe(t, newBulkFixture(t, plainAuthz(), 2), bulkLockPath, bulkLockBody(bulkReason, idsUpTo(2)...))
		},
		"bulkUnlockUnits": func(t *testing.T) headertest.Probe {
			t.Helper()

			f := newBulkFixture(t, plainAuthz(), 2)
			bulkAnswerOf(t, f.post(t, "alice", bulkLockPath, bulkLockBody(bulkReason, idsUpTo(2)...)))

			return probe(t, f, bulkUnlockPath, bulkUnlockBody(idsUpTo(2)...))
		},
	}

	// The handlers of these writes read none of the headers, so they need no
	// scenario. A new write fails until it has a scenario or a place here.
	keyless := []string{
		"lockCollection", "unlockCollection", "forceUnlockCollection",
		"lockNamespace", "unlockNamespace", "forceUnlockNamespace",
	}

	checked := 0

	for _, op := range newBulkFixture(t, plainAuthz(), 1).handler.Operations() {
		scenario, ok := scenarios[op.ID]
		if !ok {
			if headertest.Flagged(op) || (headertest.Writes(op) && !slices.Contains(keyless, op.ID)) {
				t.Errorf("%s sets a header flag or writes, and has no scenario", op.ID)
			}

			continue
		}

		checked++

		t.Run(op.ID, func(t *testing.T) {
			t.Parallel()

			if op.Method != http.MethodPost {
				t.Errorf("method = %s, want POST", op.Method)
			}

			// The inventory adapter ignores a key on a route that does not
			// take it, so the test does not check for a refusal.
			headertest.Check(t, op, scenario, headertest.Options{RefusesKey: false})
		})
	}

	if checked != len(scenarios) {
		t.Errorf("the handler describes %d of the %d operations with a scenario", checked, len(scenarios))
	}
}
