package jobs_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

var errReadCheckDown = errors.New("the authorizer is down: secret detail")

// TestDamagedRefusalChecksTheReadItself is the hostile table of the answer
// alone: the checks of the wrapper did not run. The answer names the unit only
// for a caller who holds job:read on it.
func TestDamagedRefusalChecksTheReadItself(t *testing.T) {
	t.Parallel()

	read := "job:read opentofu:acme/net"

	tests := []struct {
		name     string
		holds    []string
		fail     error
		wantCode int
	}{
		{"reader", []string{read}, nil, http.StatusConflict},
		{"no right", []string{"nothing"}, nil, http.StatusNotFound},
		{"job:cancel without job:read", []string{"job:cancel opentofu:acme/net"}, nil, http.StatusNotFound},
		{"job:read on another unit", []string{"job:read opentofu:acme/net-unt-other"}, nil, http.StatusNotFound},
		{"the authorizer fails", []string{read}, errReadCheckDown, http.StatusInternalServerError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			authz := newAuthorizer(tc.holds...)
			if tc.fail != nil {
				authz.fail[read] = tc.fail
			}

			rec := refuseDamagedAlone(t, authz, job.StateRunning)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body.String(), tc.wantCode)
			}

			body := rec.Body.String()
			if named := strings.Contains(body, testUnit); named != (tc.wantCode == http.StatusConflict) {
				t.Errorf("the answer names the unit = %t: %s", named, body)
			}

			if strings.Contains(body, "secret detail") {
				t.Errorf("the answer holds the text of the failure: %s", body)
			}
		})
	}
}

// TestDamagedRefusalNamesOnlyAKnownState proves that a state column with a
// value that this version does not know does not reach the answer.
func TestDamagedRefusalNamesOnlyAKnownState(t *testing.T) {
	t.Parallel()

	for _, state := range job.States() {
		body := refuseDamagedAlone(t, allowAll{}, state).Body.String()
		if !strings.Contains(body, `"state":"`+string(state)+`"`) {
			t.Errorf("state %q: the answer does not have it: %s", state, body)
		}
	}

	for _, state := range []job.State{"", "Running", "running ", "exploded", "<script>", "run\nning"} {
		body := refuseDamagedAlone(t, allowAll{}, state).Body.String()
		if strings.Contains(body, `"state"`) {
			t.Errorf("state %q: the answer has a state: %s", state, body)
		}

		if !strings.Contains(body, testUnit) {
			t.Errorf("state %q: the answer does not name the unit: %s", state, body)
		}
	}
}

// refuseDamagedAlone returns the answer of the wrapper for a damaged job, with
// no check before it.
func refuseDamagedAlone(t *testing.T, authz identity.Authorizer, state job.State) *httptest.ResponseRecorder {
	t.Helper()

	h, _ := damagedReadRig(t, "acme", testUnit, unitsOf(testUnit), authz)

	rec := httptest.NewRecorder()
	jobsapi.WriteDamagedRefusal(
		t.Context(),
		h.Handler,
		rec,
		jobsapi.DamagedRow{Object: unitOf(t, "acme", testUnit), Deleted: "", State: state},
	)

	return rec
}

// TestDamagedRefusalOfADeletedUnit is the hostile table for a job whose unit is
// deleted. Only job:read on the namespace shows the ID. A grant on the deleted
// unit alone, or on a new unit with its name, shows nothing.
func TestDamagedRefusalOfADeletedUnit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		holds    string
		wantCode int
	}{
		{"job:read on the namespace", "job:read acme", http.StatusConflict},
		{"job:read on the deleted unit", "job:read opentofu:acme/net-" + testUnit, http.StatusNotFound},
		{"job:cancel on the namespace", "job:cancel acme", http.StatusNotFound},
		{"job:read on another namespace", "job:read other", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h, _ := damagedReadRig(t, "acme", testUnit, unitsOf("unt-live"), newAuthorizer(tc.holds))
			rec := httptest.NewRecorder()
			jobsapi.WriteDamagedRefusal(
				t.Context(),
				h.Handler,
				rec,
				jobsapi.DamagedRow{
					Object:  identity.NamespaceObject("acme"),
					Deleted: testUnit,
					State:   job.StateRunning,
				},
			)

			body := rec.Body.String()
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d %s, want %d", rec.Code, body, tc.wantCode)
			}

			unit := `"unit":{"id":"` + testUnit + `","tool":"","name":"","deleted":true}`
			if got := strings.Contains(body, unit); got != (tc.wantCode == http.StatusConflict) {
				t.Errorf("the answer names the deleted unit = %t: %s", got, body)
			}

			if tc.wantCode != http.StatusConflict && strings.Contains(body, testUnit) {
				t.Errorf("the refusal holds the ID of the unit: %s", body)
			}
		})
	}
}
