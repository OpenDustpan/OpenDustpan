package server_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestAddMemberOfAnAgentWritesOneFailureEntry proves that the route audits
// the refusal of the service to put a principal of the kind agent in a
// group: the answer is 400 and the server scope holds one failure entry on
// the membership, and no success entry.
func TestAddMemberOfAnAgentWritesOneFailureEntry(t *testing.T) {
	t.Parallel()

	svc, st := newLimitedPrincipalStore(t)
	h := newAuditedPrincipalHandler(t, svc, st)

	var sponsor principalDoc
	mustCall(t, h, apiCall{
		http.MethodPost, "/api/server/principals", `{"subject":"sponsor","kind":"person"}`,
		http.StatusCreated,
	}, &sponsor)

	var group groupDoc
	mustCall(t, h, apiCall{http.MethodPost, "/api/server/groups", `{"name":"ops"}`, http.StatusCreated}, &group)

	dusty, err := svc.CreateAgent(t.Context(), agentCreateEntry(), principal.AgentInput{
		Subject: principal.AgentSubject, Sponsors: []string{sponsor.ID}, FallbackGroup: "", Creator: sponsor.ID,
	})
	if err != nil {
		t.Fatalf("create the agent: %v", err)
	}

	mustCall(t, h, apiCall{
		http.MethodPost, "/api/server/groups/" + group.ID + "/members",
		`{"principalID":"` + dusty.ID + `"}`, http.StatusBadRequest,
	}, nil)

	listing, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list server entries: %v", err)
	}

	object := principal.MemberRef(group.ID, dusty.ID)

	counts := countMemberOutcomes(t, listing.Entries, object)

	// The service writes its own denied entry for the refusal.
	failures, denied, successes := counts[audit.OutcomeFailure], counts[audit.OutcomeDenied], counts[audit.OutcomeSuccess]
	if failures != 1 || successes != 0 || denied != 1 {
		t.Fatalf("entries on %s: %d failure, %d denied, %d success; want 1 failure, 1 denied and no success",
			object, failures, denied, successes)
	}
}

// countMemberOutcomes counts the entries on object by outcome. It fails the
// test on a failure entry that is not a change of server:manage-groups.
func countMemberOutcomes(t *testing.T, entries []audit.Entry, object string) map[audit.Outcome]int {
	t.Helper()

	counts := map[audit.Outcome]int{}

	for i := range entries {
		e := &entries[i]
		if e.Object != object {
			continue
		}

		if e.Outcome == audit.OutcomeFailure && (e.Action != "server:manage-groups" || e.Kind != audit.KindChange) {
			t.Fatalf("entry = %+v, want a failure of server:manage-groups of the kind change", e)
		}

		counts[e.Outcome]++
	}

	return counts
}

// TestCreatePrincipalWithTheAgentSubjectWritesOneFailureEntry proves that
// the route audits the refusal of Validate for the subject of the agent
// record: the answer is 400 and the server scope holds one failure entry on
// the principals, and no principal of the subject dusty.
func TestCreatePrincipalWithTheAgentSubjectWritesOneFailureEntry(t *testing.T) {
	t.Parallel()

	svc, st := newLimitedPrincipalStore(t)
	h := newAuditedPrincipalHandler(t, svc, st)

	mustCall(t, h, apiCall{
		http.MethodPost, "/api/server/principals", `{"subject":"` + principal.AgentSubject + `","kind":"person"}`,
		http.StatusBadRequest,
	}, nil)

	listing, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list server entries: %v", err)
	}

	var failures int

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Object == "principals" && e.Outcome == audit.OutcomeFailure {
			failures++
		}
	}

	if failures != 1 {
		t.Fatalf("failure entries on principals = %d, want 1", failures)
	}

	if _, err := st.GetPrincipalBySubject(t.Context(), principal.AgentSubject); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("GetPrincipalBySubject(dusty) = %v, want ErrNotFound: the refusal stores no row", err)
	}
}

// agentCreateEntry returns the audit entry of the record of the agent that
// the test makes through the service.
func agentCreateEntry() audit.Entry {
	at := time.Date(2026, time.November, 26, 12, 0, 0, 0, time.UTC)

	return audit.Entry{
		At: at, Namespace: audit.ServerScope, Subject: "test", IDPSubject: "", TokenID: "",
		Action: "server:manage-principals", Object: "", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "",
		Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "",
		Origin: nil,
	}
}
