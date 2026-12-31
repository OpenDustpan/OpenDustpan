package runnerapi_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// lastOf returns the body of an end mark.
func lastOf(missing string) []byte {
	return []byte(`{"records":[],"last":{"missing":` + missing + `}}`)
}

// endPhase ends the operation of the claim, as the end of the phase does.
func (p *proxyEnv) endPhase() {
	p.t.Helper()

	if err := p.store.operations.Complete(p.t.Context(), p.opState().Claim); err != nil {
		p.t.Fatalf("complete the operation: %v", err)
	}
}

// TestProxyRecordsAfterThePhase proves that the proxy session of the claim that ended
// the phase still sends its records and the end mark, under its own claim.
func TestProxyRecordsAfterThePhase(t *testing.T) {
	t.Parallel()

	p := newRecordsEnv(t)
	proxy, _ := p.openProxy()
	live := p.opState().Claim

	p.endPhase()

	for _, c := range []lcall{
		recordsCall(proxy, "0", batchOf(goodRecord)), recordsCall(proxy, "1", lastOf("4")),
	} {
		if status, body := proxy.do(c); status != http.StatusNoContent {
			t.Fatalf("late request = %d %s, want 204", status, body)
		}
	}

	p.jobs.mu.Lock()
	defer p.jobs.mu.Unlock()

	want := []job.ProxyLogMark{{Batches: 1, Missing: 4}}
	if len(p.jobs.batches) != 1 || !slices.Equal(p.jobs.marks, want) {
		t.Errorf("stored %d batches and the marks %+v, want 1 and %+v", len(p.jobs.batches), p.jobs.marks, want)
	}

	for _, c := range p.jobs.proxyClaims {
		if c.Claim.Operation != live.Operation || c.Claim.Owner != live.Owner || c.Claim.Token != live.Token ||
			c.Job == "" || c.Fence.Namespace != "acme" {
			t.Errorf("claim = %+v, want the claim that ended the phase", c)
		}
	}
}

// TestEndedProxySessionDoesNothingElse is the hostile table of the exception: a proxy
// session whose phase ended reaches no other route, and no launcher session gets the
// exception.
//
// Guard under test: the path in lookupSession.
func TestEndedProxySessionDoesNothingElse(t *testing.T) {
	t.Parallel()

	for path, want := range map[string]string{
		protocol.PathProxyUpstreamCredential: protocol.ErrorClaimLost,
		protocol.PathSessionRenew:            "",
		protocol.PathSessionCredentials:      "",
		protocol.PathSessionFinish:           "",
	} {
		p := newRecordsEnv(t)
		proxy, _ := p.openProxy()
		p.endPhase()

		status, body := proxy.do(proxy.post(path, nil))
		if status != http.StatusConflict && status != http.StatusForbidden {
			t.Errorf("%s after the end = %d %s, want a refusal", path, status, body)
		}

		if want != "" && codeOf(t, body) != want {
			t.Errorf("%s after the end = %s, want the code %s", path, body, want)
		}
	}

	p := newRecordsEnv(t)
	p.openProxy()
	l := p.launch()
	p.endPhase()

	status, _ := l.do(recordsCall(l, "0", batchOf(goodRecord)))
	if status != http.StatusConflict && status != http.StatusForbidden {
		t.Errorf("launcher session after the end = %d, want a refusal", status)
	}

	if got := p.jobs.proxyBatches(); len(got) != 0 {
		t.Errorf("stored = %v, want nothing", got)
	}
}

// TestProxyRecordsTooLate proves that the refusal of the store is a refusal with an audit
// entry.
func TestProxyRecordsTooLate(t *testing.T) {
	t.Parallel()

	p := newRecordsEnv(t)
	proxy, _ := p.openProxy()
	p.endPhase()

	p.jobs.failure["proxy-append"] = job.ErrClaimLost

	status, body := proxy.do(recordsCall(proxy, "0", batchOf(goodRecord)))
	if status != http.StatusConflict || codeOf(t, body) != protocol.ErrorClaimLost {
		t.Errorf("answer = %d %s, want 409 claim lost", status, body)
	}

	checkRefusedBatch(t, p, string(body), "late")
}

// TestProxyRecordsOfARestoredJob proves that the refusal of the records of a job that a
// restore ended or removed has one audit entry, which names the restore, the claim and
// the job, and no value of the batch. The recorder of the test takes each record, so
// the handler refuses alone.
//
// Guards under test: afterRestore in latePhaseOf and in phaseOf, and
// recordRestoredRecords.
func TestProxyRecordsOfARestoredJob(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		mode, reason string
		ended        bool
	}{
		"ended by a restore, live phase":   {restoreEnds, "restored", false},
		"ended by a restore, ended phase":  {restoreEnds, "restored", true},
		"removed by a restore, live phase": {restoreRemoves, "job-gone", false},
		"removed by a restore, no phase":   {restoreRemoves, "job-gone", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newRecordsEnv(t)
			proxy, _ := p.openProxy()
			claim := p.opState().Claim

			if tt.ended {
				p.endPhase()
			}

			p.restored.restore(tt.mode)

			status, body := proxy.do(recordsCall(proxy, "0", batchOf(goodRecord, marker)))
			if status != http.StatusConflict || codeOf(t, body) != protocol.ErrorClaimLost {
				t.Errorf("answer = %d %s, want 409 claim lost", status, body)
			}

			checkRefusedBatch(t, p, string(body), tt.reason)

			e := p.audit.entriesOf(recordsRefusedAction)[0]
			want := fmt.Sprintf("claim %s token %d; job %s", claim.Operation, claim.Token, e.JobID)

			if e.Namespace != "acme" || !strings.HasPrefix(e.JobID, job.IDPrefix) || !strings.Contains(e.Reason, want) {
				t.Errorf("entry = %+v, want the namespace, the job and %q", e, want)
			}
		})
	}
}

// TestProxyRecordsHostileMarks sends end marks that are not valid.
func TestProxyRecordsHostileMarks(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		seq    string
		body   []byte
		reason string
	}{
		"with records": {
			"0", []byte(`{"records":[` + goodRecord + `],"last":{"missing":0}}`), "end-mark",
		},
		"negative":      {"0", lastOf("-1"), "log-refused"},
		"not a number":  {"0", lastOf(`"` + marker + `"`), "body-decode"},
		"above 64 bits": {"0", lastOf("99999999999999999999"), "body-decode"},
		"records under another name": {
			"0", []byte(`{"recordz":[` + goodRecord + `],"last":{"missing":0}}`), "end-mark",
		},
		"null records":         {"0", []byte(`{"records":null,"last":{"missing":0}}`), "end-mark"},
		"no number":            {"0", []byte(`{"records":[],"last":{}}`), "end-mark"},
		"null number":          {"0", lastOf("null"), "end-mark"},
		"a misspelled number":  {"0", []byte(`{"records":[],"last":{"missed":3}}`), "end-mark"},
		"another number":       {"1", lastOf("0"), "log-refused"},
		"number above the cap": {"50001", lastOf("0"), "batch-number"},
		"null and no records":  {"0", []byte(`{"records":[],"last":null}`), "record-invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newRecordsEnv(t)
			proxy, _ := p.openProxy()

			status, body := proxy.do(recordsCall(proxy, tt.seq, tt.body))
			if status != http.StatusBadRequest || codeOf(t, body) != protocol.ErrorInvalid {
				t.Errorf("answer = %d %s, want 400 invalid", status, body)
			}

			checkRefusedBatch(t, p, string(body), tt.reason)

			if len(p.jobs.marks) != 0 {
				t.Errorf("marks = %+v, want none", p.jobs.marks)
			}
		})
	}
}

// TestProxyMarkDropsUnknownFields checks an end mark with a field of a later release: the
// server stores the mark without the field.
func TestProxyMarkDropsUnknownFields(t *testing.T) {
	t.Parallel()

	p := newRecordsEnv(t)
	proxy, _ := p.openProxy()

	status, body := proxy.do(recordsCall(proxy, "0", lastOf(`3,"`+marker+`":"`+marker+`"`)))
	if status != http.StatusNoContent {
		t.Fatalf("answer = %d %s, want 204", status, body)
	}

	if want := []job.ProxyLogMark{{Batches: 0, Missing: 3}}; !slices.Equal(p.jobs.marks, want) {
		t.Errorf("marks = %+v, want %+v", p.jobs.marks, want)
	}

	checkUnknownFieldLog(t, p)
}
