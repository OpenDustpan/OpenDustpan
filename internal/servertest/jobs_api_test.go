package servertest_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/jobgate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestNamedUserJobsAPI gives both callers the same grant. Only the principal
// named by the approval default may fill the stored gate.
func TestNamedUserJobsAPI(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	h.createWorkspace("web")

	allowed := approvalCaller(h, "release")
	denied := approvalCaller(h, "other")
	h.call(http.MethodPut, "/api/dustpan/v1/namespaces/acme/approval-default",
		`{"count":1,"approvers":{"users":["release"]}}`, http.StatusOK)

	path := waitingRefresh(h)
	const approve = `{"verdict":"approve"}`

	h.token = denied.secret
	checkNamedApproval(h, h.call(http.MethodGet, path, "", http.StatusOK), allowed.id, 0)
	refusal := h.call(http.MethodPost, path+"/approvals", approve, http.StatusForbidden)
	if !strings.Contains(refusal, `"errorCode":"job.no-requirement"`) {
		t.Fatalf("unlisted approver = %s, want job.no-requirement", refusal)
	}
	checkNamedApproval(h, h.call(http.MethodGet, path, "", http.StatusOK), allowed.id, 0)

	h.token = allowed.secret
	checkNamedApproval(h, h.call(http.MethodPost, path+"/approvals", approve, http.StatusCreated), allowed.id, 1)
	checkNamedApproval(h, h.call(http.MethodGet, path, "", http.StatusOK), allowed.id, 1)
}

type approvalCredentials struct {
	id, secret string
}

// approvalCaller issues a service token and grants namespace administration.
// Even a namespace administrator must match the stored approver ID.
func approvalCaller(h *rtHarness, subject string) approvalCredentials {
	h.t.Helper()

	var principal struct {
		ID string `json:"id"`
	}
	h.decode(h.call(http.MethodPost, "/api/server/principals",
		`{"subject":"`+subject+`","kind":"service"}`, http.StatusCreated), &principal)
	h.call(http.MethodPost, "/api/server/namespaces/acme/grants",
		`{"subject":"principal:`+principal.ID+`","role":"admin"}`, http.StatusCreated)

	var token struct {
		Secret string `json:"secret"`
	}
	h.decode(h.call(http.MethodPost, "/api/server/principals/"+principal.ID+"/tokens",
		`{"name":"approver"}`, http.StatusCreated), &token)
	if token.Secret == "" || principal.ID == "" {
		h.t.Fatal("missing approver token or ID")
	}

	return approvalCredentials{id: principal.ID, secret: token.Secret}
}

// The workspace created by this test belongs to no collection.
type uncollectedWorkspace struct{}

func (uncollectedWorkspace) Collection(context.Context, identity.Object) (collection.Name, error) {
	return "", gate.ErrNotFound
}

// waitingRefresh seeds a job through the store because the public start
// route accepts only plans. A refresh has one changing phase and no plan
// binding. The production decider reads the default saved through HTTP.
func waitingRefresh(h *rtHarness) string {
	h.t.Helper()
	t := h.t

	st := h.cluster.Store(t, 0)
	ns, err := st.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	id, ok, err := st.UnitID(t.Context(), unit)
	if err != nil || !ok {
		t.Fatalf("workspace ID: found %t, %v", ok, err)
	}

	var j job.Job
	j.ID = job.ID(ident.NewID(job.IDPrefix))
	j.StartedBy, j.State, j.Source = "admin", job.StateAwaitingApproval, job.SourceAPI
	j.Spec.Unit, j.Spec.Pool = unit.WithUnitID(id), createJobPool(h, "ci")
	j.Spec.Executor, j.Spec.Operation = job.ExecutorRunner, job.OperationRefresh
	j.Spec.LocationSource = job.LocationSourceRequest

	decider, err := jobgate.New(jobgate.Config{Config: st, Members: uncollectedWorkspace{}})
	if err != nil {
		t.Fatal(err)
	}

	var input job.DecisionInput
	input.Spec, input.Source, input.Principal.Subject = j.Spec, j.Source, j.StartedBy
	decision, err := decider.Decide(t.Context(), input)
	if err != nil || !decision.Allow {
		t.Fatalf("approval decision: %v, %v", decision, err)
	}

	j.Phases = make([]job.Phase, 1)
	j.Phases[0].Kind, j.Phases[0].Gates = job.PhaseApply, decision.Gates[job.PhaseApply]

	entry := storetest.ServerChange(time.Unix(1700000000, 0).UTC(), unit.String())
	entry.Namespace, entry.Action = unit.Namespace(), string(job.ActionUnitRunApply)
	_, created, err := st.Jobs().Create(t.Context(), j, nil, ns.Fence(), []audit.Entry{entry})
	if err != nil || !created {
		t.Fatalf("seed waiting job: created %t, %v", created, err)
	}

	return jobsRoute + "/" + string(j.ID)
}

type namedJob struct {
	State  string       `json:"state"`
	Phases []namedPhase `json:"phases"`
}

type namedPhase struct {
	Gates     []namedGate    `json:"gates"`
	Approvals []namedVerdict `json:"approvals"`
}

type namedGate struct {
	Name   string   `json:"name"`
	Users  []string `json:"users"`
	Filled int      `json:"filled"`
}

type namedVerdict struct {
	Subject string   `json:"subject"`
	For     []string `json:"for"`
}

func checkNamedApproval(h *rtHarness, answer, id string, filled int) {
	h.t.Helper()
	if strings.Contains(answer, id) || strings.Contains(strings.ToLower(answer), `"userids"`) {
		h.t.Fatal("job exposed principal IDs")
	}

	var doc namedJob
	h.decode(answer, &doc)
	if len(doc.Phases) != 1 || len(doc.Phases[0].Gates) != 1 {
		h.t.Fatalf("want one gate: %s", answer)
	}

	g := doc.Phases[0].Gates[0]
	approvals := doc.Phases[0].Approvals
	name := string(gate.ScopedDefaultRequirement(gate.NamespaceScope("acme")))
	if g.Name != name || !slices.Equal(g.Users, []string{"release"}) ||
		g.Filled != filled || len(approvals) != filled {
		h.t.Fatalf("gate = %+v, approvals = %+v, want release with %d filled", g, approvals, filled)
	}

	checkNamedVerdict(h, &doc, filled)
}

func checkNamedVerdict(h *rtHarness, doc *namedJob, filled int) {
	h.t.Helper()
	g := doc.Phases[0].Gates[0]
	approvals := doc.Phases[0].Approvals
	if filled == 0 {
		if doc.State != "awaiting-approval" {
			h.t.Fatalf("before approval: %s", doc.State)
		}
		return
	}

	if approvals[0].Subject != "release" || !slices.Equal(approvals[0].For, []string{g.Name}) ||
		(doc.State != "queued" && doc.State != "dispatched") {
		h.t.Fatalf("want approval of %s by release: %+v", g.Name, doc)
	}
}

// TestOwnerJobsAPI changes the owner after the job starts. Both people
// have the same grant, but only the new owner can approve.
func TestOwnerJobsAPI(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	h.createWorkspace("web")
	old := approvalCaller(h, "former")
	current := approvalCaller(h, "release")
	const ns = "/api/dustpan/v1/namespaces/acme"
	setOwner := func(id string) {
		h.call(http.MethodPatch, ns+"/context", `{"owners":["principal:`+id+`"]}`, http.StatusOK)
	}
	setOwner(old.id)
	h.call(http.MethodPut, ns+"/approval-default", `{"count":1,"approvers":{"unitOwners":true}}`, http.StatusOK)
	path := waitingRefresh(h)
	setOwner(current.id)

	const approve = `{"verdict":"approve"}`
	h.token = old.secret
	h.call(http.MethodPost, path+"/approvals", approve, http.StatusForbidden)
	checkApproveDenials(t, h, 1)
	h.token = current.secret
	h.call(http.MethodPost, path+"/approvals", approve, http.StatusCreated)

	answer := h.call(http.MethodGet, path, "", http.StatusOK)
	var doc namedJob
	h.decode(answer, &doc)
	if len(doc.Phases) != 1 || len(doc.Phases[0].Gates) != 1 || len(doc.Phases[0].Approvals) != 1 ||
		!strings.Contains(answer, `"unitOwners":true`) || strings.Contains(answer, current.id) {
		t.Fatalf("want one owner gate with one approval and no owner ID: %s", answer)
	}
	checkNamedVerdict(h, &doc, 1)
	checkApproveDenials(t, h, 1)
}

// checkApproveDenials checks that the audit log of acme holds want denials
// of job:approve.
func checkApproveDenials(t *testing.T, h *rtHarness, want int) {
	t.Helper()

	listing, err := h.cluster.Store(t, 0).List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	got := 0
	for i := range listing.Entries {
		entry := &listing.Entries[i]
		if entry.Outcome == audit.OutcomeDenied && entry.Action == string(job.ActionJobApprove) {
			got++
		}
	}

	if got != want {
		t.Fatalf("job:approve denials in the audit log = %d, want %d", got, want)
	}
}
