package pulumi_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// jobLease is an update that job-1 started.
type jobLease struct {
	token string
	id    stack.UpdateID
}

// newJobUpdateFixture is newUpdateFixture with a service that can read each job.
func newJobUpdateFixture(t *testing.T) updateFixture {
	t.Helper()

	return newUpdateFixtureWithAuthenticator(t, allowAll(), tokenAuthenticator{}, fixtureOptions{
		gate:   nil,
		manual: nil, jobs: anyJob{}, checker: nil, limit: 0, cutoff: 0, replayer: nil,
		guard: nil, placer: nil, placement: nil,
	})
}

// startByJob creates an update as creator and starts it as job-1.
func startByJob(t *testing.T, f updateFixture, creator string, version int64) jobLease {
	t.Helper()

	u, err := f.updates.Create(
		stack.WithJob(t.Context(), "job-1"),
		f.ref,
		stack.Plan{
			Kind:         stack.KindUpdate,
			DryRun:       false,
			CreatedBy:    creator,
			RestoredFrom: 0,
			GitHead:      "",
			GateBasis:    "",
		},
	)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	started, err := f.updates.StartBy(
		t.Context(),
		f.ref,
		u.ID,
		stack.StartedBy{TokenID: "", JobID: "job-1", CLIVersion: "", GateRevision: ""},
		version,
	)
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	return jobLease{id: u.ID, token: started.Token.Reveal()}
}

// lateRequest is a lease request that a job sends after its end. kind is the
// kind that the audit entry names.
type lateRequest struct {
	target    func(paths updatePaths) string
	name      string
	kind      string
	method    string
	body      string
	journaled int64
}

func lateRequests() []lateRequest {
	const post, patch = http.MethodPost, http.MethodPatch

	return []lateRequest{
		{
			name: "checkpoint", kind: "checkpoint", method: patch, journaled: 0,
			target: func(p updatePaths) string { return p.Checkpoint },
			body:   `{"version":3,"deployment":{"resources":[]}}`,
		},
		{
			name: "checkpoint verbatim", kind: "checkpoint", method: patch, journaled: 0,
			target: func(p updatePaths) string { return p.Verbatim },
			body:   `{"version":3,"sequenceNumber":1,"untypedDeployment":{"deployment":{}}}`,
		},
		{
			name: "checkpoint delta", kind: "checkpoint", method: patch, journaled: 0,
			target: func(p updatePaths) string { return p.Delta },
			body: `{"version":3,"checkpointHash":"` + strings.Repeat("0", 64) +
				`","sequenceNumber":2,"deploymentDelta":[` + deltaEditJSON(25, 26, "3") + `]}`,
		},
		{
			name:      "journal entries",
			kind:      "journal",
			method:    patch,
			journaled: 1,
			target: func(p updatePaths) string {
				return strings.Replace(p.Events, "/events/batch", "/journalentries", 1)
			},
			body: `{"entries":[{"version":1,"kind":0,"sequenceID":1,"operationID":1,"removeOld":null,"removeNew":null}]}`,
		},
		{
			name: "events", kind: "events", method: post, journaled: 0,
			target: func(p updatePaths) string { return p.Events }, body: `{"events":[]}`,
		},
	}
}

// sendLate starts an update as job-1, ends the job, and sends r. It wants 401.
func sendLate(t *testing.T, f updateFixture, creator string, r lateRequest) jobLease {
	t.Helper()

	l := startByJob(t, f, creator, r.journaled)
	f.mem.jobEnded.Store(true)

	status, body := f.doUpdate(t, leaseRequest(r.method, r.target(mintedPaths(l.id)), l.token, r.body))
	if status != http.StatusUnauthorized {
		t.Fatalf("%s after the job = %d (%s), want 401", r.name, status, body)
	}

	return l
}

// TestLateLeaseRequestLeavesARecord sends each kind of write of a job after its
// end. The audit log names the job, the update and the kind of the request, and
// the log of the server names the refusal.
func TestLateLeaseRequestLeavesARecord(t *testing.T) {
	t.Parallel()

	for _, r := range lateRequests() {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()

			f := newJobUpdateFixture(t)
			l := sendLate(t, f, "alice", r)

			denied := noCollectionDenials(f)
			if len(denied) != 1 {
				t.Fatalf("denied entries = %d, want 1", len(denied))
			}

			checkLateEntry(t, &denied[0], l, r.kind)

			if logs := f.audit.logs.String(); !strings.Contains(logs, "lease refused: job of update ended") {
				t.Errorf("log %q does not name the refusal", logs)
			}
		})
	}
}

// checkLateEntry wants e to name the job, the update and the kind of a refused
// request of l.
func checkLateEntry(t *testing.T, e *audit.Entry, l jobLease, kind string) {
	t.Helper()

	if e.JobID != "job-1" || e.Version != l.id.String() || e.Action != string(identity.ActionUnitWrite) {
		t.Errorf("entry names the job %q, the update %q and the action %q", e.JobID, e.Version, e.Action)
	}

	if want := "the job phase that started the update ended: refused " + kind; !strings.HasPrefix(e.Reason, want) {
		t.Errorf("reason = %q, want the prefix %q", e.Reason, want)
	}
}

// TestLateLeaseRequestCountsALostRecord sends a late request whose entry cannot
// be stored. The refusal stays, and the server counts the lost entry once.
func TestLateLeaseRequestCountsALostRecord(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, creator string
		broken        bool
	}{
		{name: "the store fails", creator: "alice", broken: true},
		{name: "the update has no creator", creator: "", broken: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newJobUpdateFixture(t)
			if tc.broken {
				f.audit.breakStore()
			}

			sendLate(t, f, tc.creator, lateRequests()[0])

			if f.audit.lost != 1 {
				t.Errorf("lost entries = %d, want 1", f.audit.lost)
			}
		})
	}
}

// TestStartWithoutLiveClaimLeavesARecord starts an update when the store finds
// no live claim of the job. The answer is 401, and the audit log has the denial.
func TestStartWithoutLiveClaimLeavesARecord(t *testing.T) {
	t.Parallel()

	f := newJobUpdateFixture(t)

	u, err := f.updates.Create(
		t.Context(), f.ref,
		stack.Plan{Kind: stack.KindUpdate, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: "", GateBasis: ""},
	)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	f.mem.jobEnded.Store(true)

	status, body := f.doUpdate(t, accessRequest(http.MethodPost, mintedPaths(u.ID).Start, `{}`))
	if status != http.StatusUnauthorized {
		t.Fatalf("start = %d (%s), want 401", status, body)
	}

	denied := noCollectionDenials(f)
	if len(denied) != 1 || !strings.HasPrefix(denied[0].Reason, "the job has no live claim on the stack") {
		t.Errorf("denied entries = %+v, want one that names the claim", denied)
	}
}
