package servertest_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
)

// TestMachineEligibility reads a rule and a stored job through the HTTP API.
// The same ID can fill the rule but cannot fill a humans-only default.
func TestMachineEligibility(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	h.createWorkspace("web")
	bot := approvalCaller(h, "release")
	newJobPerson(h, "reviewer")

	const rule = "/api/dustpan/v1/namespaces/acme/approval-rules/check"
	h.call(http.MethodPut, rule, `{"count":1,"approvers":{"machineIds":["`+bot.id+`"]}}`, http.StatusOK)

	var read struct {
		Approvers machineView `json:"approvers"`
	}
	h.decode(h.call(http.MethodGet, rule, "", http.StatusOK), &read)
	read.Approvers.check(t, "named")

	// An answer sent back by a client cannot override the new restriction.
	body := `{"count":1,"approvers":{"users":["reviewer"],"machineIds":["` + bot.id + `"],"humansOnly":true,
		"machineEligibility":{"machinesAlone":true,"entries":[{"eligible":true,"reason":"named"}]}}}`
	read.Approvers.Eligibility = nil
	h.decode(h.call(http.MethodPut, approvalDefaultRoute, body, http.StatusOK), &read)
	read.Approvers.check(t, "humans-only")

	var doc struct {
		Phases []eligibilityPhase `json:"phases"`
	}
	h.decode(h.call(http.MethodGet, waitingRefresh(h), "", http.StatusOK), &doc)
	if len(doc.Phases) != 1 || len(doc.Phases[0].Gates) != 1 {
		t.Fatalf("want one gate, got %+v", doc)
	}
	doc.Phases[0].Gates[0].check(t, "humans-only")
}

type eligibilityPhase struct {
	Gates []machineView `json:"gates"`
}

type machineView struct {
	Eligibility *eligibilityAnswer `json:"machineEligibility"`
}

type eligibilityAnswer struct {
	Alone   bool               `json:"machinesAlone"`
	Entries []eligibilityEntry `json:"entries"`
}

type eligibilityEntry struct {
	Eligible bool   `json:"eligible"`
	Reason   string `json:"reason"`
}

func (v machineView) check(t *testing.T, reason string) {
	t.Helper()
	want := reason == "named"
	e := v.Eligibility
	if e == nil || e.Alone != want || len(e.Entries) != 1 ||
		e.Entries[0].Eligible != want || e.Entries[0].Reason != reason {
		t.Fatalf("machine eligibility = %+v, want %t (%s)", e, want, reason)
	}
}
