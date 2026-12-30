package servertest_test

import (
	"context"
	"io"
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
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

const (
	approvalDefaultRoute = "/api/dustpan/v1/namespaces/acme/approval-default"
	approveBody          = `{"verdict":"approve"}`
)

// TestNamedUserJobsAPI gives both people the same grant. Only the person
// named by the approval default may fill the stored gate, and only in a session.
func TestNamedUserJobsAPI(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	h.createWorkspace("web")

	role := approverRole(h)
	allowed, denied := newJobPerson(h, "release"), newJobPerson(h, "other")
	grantJobRole(h, allowed.id, role)
	grantJobRole(h, denied.id, role)
	h.call(http.MethodPut, approvalDefaultRoute, `{"count":1,"approvers":{"users":["release"]}}`, http.StatusOK)

	path := waitingRefresh(h)

	checkNamedApproval(h, denied.request(h, path, http.StatusOK), allowed.id, 0)
	refusal := denied.request(h, path+"/approvals", http.StatusForbidden)
	if !strings.Contains(refusal, `"errorCode":"job.no-requirement"`) {
		t.Fatalf("unlisted approver = %s, want job.no-requirement", refusal)
	}

	// The token of the named person is a machine, which the default does not name.
	h.token = allowed.personalToken(h)
	refusal = h.call(http.MethodPost, path+"/approvals", approveBody, http.StatusForbidden)
	if !strings.Contains(refusal, `"errorCode":"job.no-requirement"`) {
		t.Fatalf("token of the named person = %s, want job.no-requirement", refusal)
	}
	checkNamedApproval(h, denied.request(h, path, http.StatusOK), allowed.id, 0)

	checkNamedApproval(h, allowed.request(h, path+"/approvals", http.StatusCreated), allowed.id, 1)
	checkNamedApproval(h, allowed.request(h, path, http.StatusOK), allowed.id, 1)
}

// TestMachineApprovalJobsAPI names one of two service principals with the same
// grant. Only the named one approves with its access token, and the job and the
// audit log mark the approval as one of a machine.
func TestMachineApprovalJobsAPI(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	h.createWorkspace("web")

	named, other := approvalCaller(h, "release"), approvalCaller(h, "other")
	h.call(http.MethodPut, approvalDefaultRoute, `{"count":1,"approvers":{"machineIds":["release"]}}`,
		http.StatusUnprocessableEntity)
	h.call(http.MethodPut, approvalDefaultRoute, `{"count":1,"approvers":{"machineIds":["`+named.id+`"]}}`,
		http.StatusOK)

	path := waitingRefresh(h)

	// A client cannot choose the credential or the requirement that its approval fills.
	const body = `{"verdict":"approve","machine":false,"for":["other"]}`
	h.token = other.secret
	refusal := h.call(http.MethodPost, path+"/approvals", body, http.StatusForbidden)
	if !strings.Contains(refusal, `"errorCode":"job.no-requirement"`) {
		t.Fatalf("machine that is not named = %s, want job.no-requirement", refusal)
	}

	h.token = named.secret
	h.call(http.MethodPost, path+"/approvals", body, http.StatusCreated)

	var doc machineJob
	h.decode(h.call(http.MethodGet, path, "", http.StatusOK), &doc)

	checkMachineVerdict(t, &doc, named.id)
	checkApproveDenials(t, h, 1)
	checkMachineAudit(t, h, named.id, named.tokenID)
}

func checkMachineVerdict(t *testing.T, doc *machineJob, id string) {
	t.Helper()

	if len(doc.Phases) != 1 || len(doc.Phases[0].Gates) != 1 || len(doc.Phases[0].Approvals) != 1 ||
		!slices.Equal(doc.Phases[0].Gates[0].MachineIDs, []string{id}) || !doc.Phases[0].Approvals[0].Machine {
		t.Fatalf("job = %+v, want one gate that names the machine and one machine approval", doc)
	}

	if doc.State != "queued" && doc.State != "dispatched" {
		t.Fatalf("state = %s, want queued or dispatched", doc.State)
	}

	phase := doc.Phases[0]
	name := phase.Gates[0].Name
	if name == "" || name == "other" || !slices.Equal(phase.Approvals[0].For, []string{name}) {
		t.Fatalf("approval fills %v, want the stored requirement %q", phase.Approvals[0].For, name)
	}
}

// TestHumansOnlyJobsAPI uses both credentials of the same named person.
// Only the session may fill this requirement.
func TestHumansOnlyJobsAPI(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	h.createWorkspace("web")
	role := approverRole(h)
	person := newJobPerson(h, "release")
	grantJobRole(h, person.id, role)

	body := `{"count":1,"approvers":{"users":["release"],"machineIds":["` + person.id + `"],"humansOnly":true}}`
	saved := h.call(http.MethodPut, approvalDefaultRoute, body, http.StatusOK)
	if !strings.Contains(saved, `"humansOnly":true`) {
		t.Fatalf("saved default lost humansOnly: %s", saved)
	}

	path := waitingRefresh(h)
	h.token = person.personalToken(h)
	refused := h.call(http.MethodPost, path+"/approvals", approveBody, http.StatusForbidden)
	if !strings.Contains(refused, `"errorCode":"job.no-requirement"`) || !strings.Contains(refused, "only a person") {
		t.Fatalf("token answer = %s, want a refusal that names the humans-only rule", refused)
	}

	checkHumansOnlyDenial(h, person.machineAnswer(h, http.MethodGet, path, "", http.StatusOK), person.id)

	var approved machineJob
	h.decode(person.machineAnswer(h, http.MethodPost, path+"/approvals", approveBody, http.StatusCreated), &approved)
	if len(approved.Phases) != 1 || len(approved.Phases[0].Approvals) != 1 || approved.Phases[0].Approvals[0].Machine ||
		(approved.State != "queued" && approved.State != "dispatched") {
		t.Fatalf("job = %+v, want one session approval and a ready job", approved)
	}
}

// checkHumansOnlyDenial verifies the stored gate, unchanged approval list and audit entry.
func checkHumansOnlyDenial(h *rtHarness, body, id string) {
	h.t.Helper()

	var doc machineJob
	h.decode(body, &doc)
	if doc.State != "awaiting-approval" || len(doc.Phases) != 1 || len(doc.Phases[0].Gates) != 1 ||
		len(doc.Phases[0].Approvals) != 0 ||
		!doc.Phases[0].Gates[0].HumansOnly || !slices.Equal(doc.Phases[0].Gates[0].MachineIDs, []string{id}) {
		h.t.Fatalf("job = %+v, want the humans-only rule and no approvals", doc)
	}

	checkApproveDenials(h.t, h, 1)
}

type machineJob struct {
	State  string         `json:"state"`
	Phases []machinePhase `json:"phases"`
}

type machinePhase struct {
	Gates     []machineGate    `json:"gates"`
	Approvals []machineVerdict `json:"approvals"`
}

type machineGate struct {
	Name       string   `json:"name"`
	HumansOnly bool     `json:"humansOnly"`
	MachineIDs []string `json:"machineIds"`
}

type machineVerdict struct {
	For     []string `json:"for"`
	Machine bool     `json:"machine"`
}

// checkMachineAudit checks that one audit entry marks the approval of the
// machine id.
func checkMachineAudit(t *testing.T, h *rtHarness, id, tokenID string) {
	t.Helper()

	listing, err := h.cluster.Store(t, 0).List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("audit entries: %v", err)
	}

	for i := range listing.Entries {
		got := map[string]string{}
		for _, c := range listing.Entries[i].Changes {
			got[c.Key] = c.New
		}

		if got["machine"] == "true" && got["machineId"] == id &&
			got["credential"] == string(identity.CredentialAccessToken) && listing.Entries[i].TokenID == tokenID {
			// The admin issued the token and started the job. The machine is
			// a different principal, so the approval counts and gets a mark.
			if got["tokenCreatedByStarter"] != "true" {
				t.Fatalf("tokenCreatedByStarter = %q, want true", got["tokenCreatedByStarter"])
			}

			return
		}
	}

	t.Fatal("no audit entry marks the approval of the machine")
}

// approverRole creates a role that reads and approves jobs, and returns its ID.
func approverRole(h *rtHarness) string {
	h.t.Helper()

	return createJobObject(h, "roles",
		`{"name":"approvers","actions":["namespace:read","job:read","job:approve"]}`)
}

// tokenOf issues an access token of the principal id.
func tokenOf(h *rtHarness, id string) approvalCredentials {
	h.t.Helper()

	var token struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	h.decode(h.call(http.MethodPost, "/api/server/principals/"+id+"/tokens", `{"name":"approver"}`,
		http.StatusCreated), &token)

	if token.ID == "" || token.Secret == "" {
		h.t.Fatal("missing the token ID or secret")
	}

	return approvalCredentials{id: id, tokenID: token.ID, secret: token.Secret}
}

type approvalCredentials struct {
	id, tokenID, secret string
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

	return tokenOf(h, principal.ID)
}

type workspaceMembership struct{ reader inventory.Reader }

func (m workspaceMembership) Collection(ctx context.Context, unit identity.Object) (collection.Name, error) {
	e, err := m.reader.GetUnit(ctx, unit.UnitID())
	if err != nil {
		return "", err
	}
	if e.Collection == "" {
		return "", gate.ErrNotFound
	}
	return collection.ParseName(e.Collection)
}

// waitingRefresh seeds a job through the store because the public start
// route accepts only plans. A refresh has one changing phase and no plan
// binding. The production decider reads the default saved through HTTP.
func waitingRefresh(h *rtHarness) string {
	h.t.Helper()

	return waitingRefreshInPool(h, "ci")
}

func waitingRefreshInPool(h *rtHarness, pool string) string {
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
	j.Spec.Unit, j.Spec.Pool = unit.WithUnitID(id), createJobPool(h, pool)
	j.Spec.Executor, j.Spec.Operation = job.ExecutorRunner, job.OperationRefresh
	j.Spec.LocationSource = job.LocationSourceRequest

	decider, err := jobgate.New(jobgate.Config{Config: st, Members: workspaceMembership{reader: st}})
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
	Groups    []string `json:"groups"`
	Approvals int      `json:"approvals"`
	Name      string   `json:"name"`
	Users     []string `json:"users"`
	Filled    int      `json:"filled"`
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
	role := approverRole(h)
	old, current := newJobPerson(h, "former"), newJobPerson(h, "release")
	grantJobRole(h, old.id, role)
	grantJobRole(h, current.id, role)
	const ns = "/api/dustpan/v1/namespaces/acme"
	setOwner := func(id string) {
		h.call(http.MethodPatch, ns+"/context", `{"owners":["principal:`+id+`"]}`, http.StatusOK)
	}
	setOwner(old.id)
	h.call(http.MethodPut, ns+"/approval-default", `{"count":1,"approvers":{"unitOwners":true}}`, http.StatusOK)
	path := waitingRefresh(h)
	setOwner(current.id)

	old.request(h, path+"/approvals", http.StatusForbidden)
	checkApproveDenials(t, h, 1)
	current.request(h, path+"/approvals", http.StatusCreated)

	answer := current.request(h, path, http.StatusOK)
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

// TestSeveralRequirementsJobsAPI uses the same session before and after the
// named user gets permission to approve. Only that user can fill the last slot.
func TestSeveralRequirementsJobsAPI(t *testing.T) {
	t.Parallel()
	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	people, approver := requirementDefaults(h)
	path := waitingRefresh(h)
	checkApproveDenials(t, h, 0)

	named := people[len(people)-1]
	checkHiddenJob(h, named, path)
	// The route checks namespace:read before it checks job:read.
	reader := createJobObject(h, "roles", `{"name":"read-jobs","actions":["namespace:read","job:read"]}`)
	grantJobRole(h, named.id, reader)

	for i, person := range people {
		checkRequirements(h, person.request(h, path, http.StatusOK), i)
		if person.id == named.id {
			checkReaderRefusal(h, person, path)
			grantJobRole(h, person.id, approver)
		}
		checkRequirements(h, person.request(h, path+"/approvals", http.StatusCreated), i+1)
		checkRequirements(h, person.request(h, path, http.StatusOK), i+1)
	}
	checkApproveDenials(t, h, 1)
}

type jobPerson struct {
	id     string
	secret session.Secret
}

func requirementDefaults(h *rtHarness) ([]jobPerson, string) {
	h.t.Helper()
	const ns = "/api/dustpan/v1/namespaces/acme"
	h.createWorkspace("web")
	h.call(http.MethodPost, ns+"/collections", `{"name":"payments"}`, http.StatusCreated)
	h.call(
		http.MethodPut,
		"/api/inventory/unit-collection?unit=opentofu:acme/web",
		`{"collection":"payments"}`,
		http.StatusOK,
	)
	group := createJobObject(h, "groups", `{"name":"platform"}`)
	approver := approverRole(h)
	first, second, release := newJobPerson(h, "alex"), newJobPerson(h, "sam"), newJobPerson(h, "release")
	for _, id := range []string{first.id, second.id} {
		grantJobRole(h, id, approver)
		h.call(http.MethodPost, "/api/server/groups/"+group+"/members", `{"principalID":"`+id+`"}`, http.StatusCreated)
	}
	h.call(http.MethodPut, ns+"/approval-default", `{"count":2,"approvers":{"groups":["platform"]}}`, http.StatusOK)
	h.call(
		http.MethodPut,
		ns+"/collections/payments/approval-default",
		`{"count":1,"approvers":{"users":["release"]}}`,
		http.StatusOK,
	)
	return []jobPerson{first, second, release}, approver
}

func createJobObject(h *rtHarness, kind, body string) string {
	h.t.Helper()
	var obj struct {
		ID string `json:"id"`
	}
	h.decode(h.call(http.MethodPost, "/api/server/"+kind, body, http.StatusCreated), &obj)
	if obj.ID == "" {
		h.t.Fatalf("missing ID for %s", kind)
	}
	return obj.ID
}

func grantJobRole(h *rtHarness, id, role string) {
	h.t.Helper()
	h.call(http.MethodPost, "/api/server/namespaces/acme/grants",
		`{"subject":"principal:`+id+`","role":"`+role+`"}`, http.StatusCreated)
}

func newJobPerson(h *rtHarness, subject string) jobPerson {
	h.t.Helper()
	id := createJobObject(h, "principals", `{"subject":"`+subject+`","kind":"person"}`)
	sessions, err := session.NewSessions(
		session.SessionsConfig{Store: h.cluster.Store(h.t, 0), Providers: nil, Inactivity: nil, Now: nil},
	)
	if err != nil {
		h.t.Fatal(err)
	}
	now := sessions.Now()
	entry := storetest.ServerChange(now, id)
	entry.Action = "session:start"
	_, secret, err := sessions.Start(h.t.Context(), entry, session.Start{
		AuthTime:    now,
		PrincipalID: id,
		Provider:    "corp",
		SourceIP:    "192.0.2.1",
		UserAgent:   "test",
		Generation:  0,
		Stored:      false, Reason: "",
		Alert: nil,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return jobPerson{id: id, secret: secret}
}

// personalToken makes a personal access token in the session of p.
func (p jobPerson) personalToken(h *rtHarness) string {
	h.t.Helper()

	var token struct {
		Secret string `json:"secret"`
	}
	answer := p.send(h, http.MethodPost, "/api/dustpan/v1/me/tokens", `{"name":"laptop"}`, http.StatusCreated)
	h.decode(answer, &token)

	if token.Secret == "" {
		h.t.Fatal("missing the personal token")
	}

	return token.Secret
}

// machineAnswer permits the principal ID only in the explicit machine list.
// The rest of the response must still contain no session or principal data.
func (p jobPerson) machineAnswer(h *rtHarness, method, path, body string, want int) string {
	h.t.Helper()

	answer := p.send(h, method, path, body, want)
	p.checkBody(h.t, strings.Replace(answer, `"machineIds":["`+p.id+`"]`, "", 1))

	return answer
}

// request reads the job at path, or approves it when path ends in /approvals.
func (p jobPerson) request(h *rtHarness, path string, want int) string {
	h.t.Helper()
	method, body := http.MethodGet, ""
	if strings.HasSuffix(path, "/approvals") {
		method, body = http.MethodPost, approveBody
	}
	answer := p.send(h, method, path, body, want)
	p.checkBody(h.t, answer)
	return answer
}

// send sends one request in the session of p, and checks the headers of the answer.
func (p jobPerson) send(h *rtHarness, method, path, body string, want int) string {
	h.t.Helper()
	req, err := http.NewRequestWithContext(h.t.Context(), method, h.cluster.URL(0)+path, strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Cookie", "__Host-dustpan_session="+p.secret.Reveal())
	req.Header.Set("X-Dustpan-Csrf", session.CSRFValue(p.secret))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	data, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err != nil || closeErr != nil {
		h.t.Fatalf("read response: %v %v", err, closeErr)
	}
	if resp.StatusCode != want {
		h.t.Fatalf("%s %s: status %d, want %d", method, path, resp.StatusCode, want)
	}
	p.checkHeaders(h.t, resp)
	return string(data)
}

func (p jobPerson) checkHeaders(t *testing.T, resp *http.Response) {
	t.Helper()
	if resp.StatusCode >= 400 && (resp.Header.Get("ETag") != "" || resp.Header.Get("Location") != "") {
		t.Fatal("job refusal returned success headers")
	}
	var headers strings.Builder
	if err := resp.Header.Write(&headers); err != nil {
		t.Fatal(err)
	}
	p.checkBody(t, headers.String())
}

// checkBody checks that a part of an answer holds no session or principal data.
func (p jobPerson) checkBody(t *testing.T, answer string) {
	t.Helper()
	for _, private := range []string{p.secret.Reveal(), session.CSRFValue(p.secret), p.id} {
		if strings.Contains(answer, private) {
			t.Fatal("job exposed session or principal data")
		}
	}
	if strings.Contains(strings.ToLower(answer), "userids") {
		t.Fatal("job exposed user IDs")
	}
}

func checkHiddenJob(h *rtHarness, p jobPerson, path string) {
	h.t.Helper()
	unknown := jobsRoute + "/" + ident.NewID(job.IDPrefix)
	for _, suffix := range []string{"", "/approvals"} {
		hidden := p.request(h, path+suffix, http.StatusNotFound)
		missing := p.request(h, unknown+suffix, http.StatusNotFound)
		if hidden != missing || strings.Contains(hidden, "platform") || strings.Contains(hidden, "release") {
			h.t.Fatal("the response distinguishes an unreadable job from an unknown job")
		}
	}
}

func checkReaderRefusal(h *rtHarness, p jobPerson, path string) {
	h.t.Helper()
	st := h.cluster.Store(h.t, 0)
	id := job.ID(strings.TrimPrefix(path, jobsRoute+"/"))
	before, err := st.Jobs().Get(h.t.Context(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	answer := p.request(h, path+"/approvals", http.StatusForbidden)
	if !strings.Contains(answer, `"errorCode":"access.denied"`) || strings.Contains(answer, "phases") ||
		strings.Contains(answer, "platform") ||
		strings.Contains(answer, "release") {
		h.t.Fatal("want access.denied without job data")
	}
	after, err := st.Jobs().Get(h.t.Context(), id)
	if err != nil || after.Version != before.Version || after.State != job.StateAwaitingApproval ||
		len(after.Phases) != 1 ||
		len(after.Phases[0].Approvals) != 2 {
		h.t.Fatalf("denied approval changed the job: %v", err)
	}
	checkRequirements(h, p.request(h, path, http.StatusOK), 2)
	checkReaderAudit(h)
}

func checkReaderAudit(h *rtHarness) {
	h.t.Helper()
	st := h.cluster.Store(h.t, 0)
	listing, err := st.List(h.t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		h.t.Fatal(err)
	}
	const reason = "denied by policy on POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals"
	count := 0
	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action != string(job.ActionJobApprove) || e.Subject != "release" {
			continue
		}
		count++
		if e.Outcome != audit.OutcomeDenied || e.Namespace != "acme" || e.Object != "opentofu:acme/web" ||
			e.Reason != reason || len(e.Changes) != 0 {
			h.t.Fatal("wrong outcome, scope, reason or changes for the approval denial")
		}
	}
	if count != 1 {
		h.t.Fatalf("job:approve entries for release = %d, want one denial", count)
	}
}

func checkRequirements(h *rtHarness, answer string, n int) {
	h.t.Helper()
	var doc namedJob
	h.decode(answer, &doc)
	if len(doc.Phases) != 1 || len(doc.Phases[0].Gates) != 2 || len(doc.Phases[0].Approvals) != n {
		h.t.Fatalf("want two gates and %d approvals", n)
	}
	if n < 3 && doc.State != "awaiting-approval" || n == 3 && doc.State != "queued" && doc.State != "dispatched" {
		h.t.Fatalf("state after %d approvals: %s", n, doc.State)
	}
	ns := string(gate.ScopedDefaultRequirement(gate.NamespaceScope("acme")))
	col := string(gate.ScopedDefaultRequirement(gate.CollectionScope("acme", "payments")))
	checkRequirementGates(h.t, doc.Phases[0].Gates, ns, col, n)
	subjects := []string{"alex", "sam", "release"}
	requirements := []string{ns, ns, col}
	for i, a := range doc.Phases[0].Approvals {
		if a.Subject != subjects[i] || !slices.Equal(a.For, []string{requirements[i]}) {
			h.t.Fatalf("wrong subject or requirement for approval %d", i)
		}
	}
}

func checkRequirementGates(t *testing.T, gates []namedGate, ns, col string, n int) {
	t.Helper()
	group, user := gates[0], gates[1]
	if group.Name != ns {
		group, user = user, group
	}
	if group.Name != ns || group.Approvals != 2 || group.Filled != min(n, 2) ||
		!slices.Equal(group.Groups, []string{"platform"}) ||
		len(group.Users) != 0 {
		t.Fatalf("wrong namespace gate at approval count %d", n)
	}
	if user.Name != col || user.Approvals != 1 || user.Filled != max(0, n-2) ||
		!slices.Equal(user.Users, []string{"release"}) ||
		len(user.Groups) != 0 {
		t.Fatalf("wrong collection gate at approval count %d", n)
	}
}
