package runnerproxysvc_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// sentBatch is one call of a sender.
type sentBatch struct {
	seq     int
	records []jobproxy.Record
}

// fakeSender keeps the batches. It answers the first calls with errs, and then
// takes each batch.
type fakeSender struct {
	mu   sync.Mutex
	errs []error
	sent []sentBatch
}

// newSender returns a sender that answers its first calls with errs.
func newSender(errs ...error) *fakeSender {
	return &fakeSender{mu: sync.Mutex{}, errs: errs, sent: nil}
}

func (s *fakeSender) SendRecords(_ context.Context, seq int, records []jobproxy.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.sent = append(s.sent, sentBatch{seq: seq, records: records})

	if len(s.errs) == 0 {
		return nil
	}

	err := s.errs[0]
	s.errs = s.errs[1:]

	return err
}

func (s *fakeSender) batches() []sentBatch {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]sentBatch(nil), s.sent...)
}

// sinkRecord returns a refused record.
func sinkRecord(id int64, host string) proxy.Record {
	r := recordOf(http.MethodGet, host, "/v1", proxy.ReasonNoRuleMatched)
	r.ID, r.Part, r.Operation = id, jobproxy.PartRefused, jobproxy.OperationPlan
	r.Time = time.Date(2026, time.December, 22, 10, 0, 0, 0, time.UTC)

	return r
}

// TestRecordSenderNumbers checks that a batch keeps its number until the sender
// takes it, and that the next batch has the next number.
func TestRecordSenderNumbers(t *testing.T) {
	t.Parallel()

	sender := newSender(net.ErrClosed)
	log := &strings.Builder{}
	sink := runnerproxysvc.NewServerSinkForTest(t, log, sender)

	first, second := []proxy.Record{sinkRecord(1, "a.example.com")}, []proxy.Record{sinkRecord(2, "b.example.com")}

	if err := sink(first); err == nil || errors.Is(err, proxy.ErrRecordsRefused) {
		t.Errorf("a failure of the network = %v, want an error that is not final", err)
	}

	for _, b := range [][]proxy.Record{first, second} {
		if err := sink(b); err != nil {
			t.Errorf("Write = %v", err)
		}
	}

	sent := sender.batches()
	seqs := make([]int, 0, len(sent))

	for _, b := range sent {
		seqs = append(seqs, b.seq)
	}

	if len(seqs) != 3 || seqs[0] != 0 || seqs[1] != 0 || seqs[2] != 1 {
		t.Errorf("numbers = %v, want 0, 0 and 1", seqs)
	}

	if log.Len() != 0 {
		t.Errorf("the job log = %q, want nothing from this sink", log)
	}
}

// TestRecordSenderRefused checks that a final error reaches the core, and that
// the job log names it.
func TestRecordSenderRefused(t *testing.T) {
	t.Parallel()

	log := &strings.Builder{}
	sink := runnerproxysvc.NewServerSinkForTest(t, log, newSender(proxy.ErrRecordsRefused))

	if err := sink([]proxy.Record{sinkRecord(1, "a.example.com")}); !errors.Is(err, proxy.ErrRecordsRefused) {
		t.Errorf("Write = %v, want %v", err, proxy.ErrRecordsRefused)
	}

	if want := "blocked by the job proxy: - -: records-unavailable\n"; log.String() != want {
		t.Errorf("the job log = %q, want %q", log, want)
	}
}

// TestRecordSenderCleans checks that hostile text of a step does not make a
// batch that the server refuses.
//
// Guard under test: Clean in serverRecord.
func TestRecordSenderCleans(t *testing.T) {
	t.Parallel()

	r := sinkRecord(1, "a\r\nforged")
	r.Method, r.Path = "get it", "/a?token=x"

	sender := newSender()
	if err := runnerproxysvc.NewServerSinkForTest(t, &strings.Builder{}, sender)([]proxy.Record{r}); err != nil {
		t.Fatal(err)
	}

	got := sender.batches()[0].records

	_, err := jobproxy.NewRecordBatch(got)
	if err != nil || got[0].Host != "" || got[0].Path != "" || got[0].Method != "" {
		t.Errorf("records = %+v, %v; want an empty method, host and path", got, err)
	}
}

// TestEachReasonIsARecordReason checks that the server knows each reason that the
// core of the job proxy can give.
func TestEachReasonIsARecordReason(t *testing.T) {
	t.Parallel()

	for _, r := range []proxy.Reason{
		proxy.ReasonNone, proxy.ReasonBadTarget, proxy.ReasonBadRequest, proxy.ReasonNoRuleHost,
		proxy.ReasonNoRuleMatched, proxy.ReasonPathNotCanonical, proxy.ReasonAuthOverHTTP, proxy.ReasonHostMismatch,
		proxy.ReasonModeNotAllowed, proxy.ReasonGuardRefused, proxy.ReasonResolveFailed, proxy.ReasonDialFailed,
		proxy.ReasonTLSVersion, proxy.ReasonUpstreamFailed, proxy.ReasonAuthUnavailable, proxy.ReasonAuthInResponse,
		proxy.ReasonEncodedResponse, proxy.ReasonBodyTooLarge, proxy.ReasonTooBusy, proxy.ReasonTimeout,
		proxy.ReasonRecordsUnavailable,
	} {
		if !jobproxy.RecordReason(r).Valid() {
			t.Errorf("the reason %q is not a record reason", r)
		}
	}
}

// answerTransport answers each call with a status and a body, and keeps the
// last request.
type answerTransport struct {
	status int
	body   string
	last   *session.Request
}

func (a *answerTransport) Do(_ context.Context, req *session.Request) (*session.Response, error) {
	a.last = req

	if a.status == 0 {
		return nil, net.ErrClosed
	}

	return &session.Response{Status: a.status, Body: []byte(a.body), RetryAfter: 0}, nil
}

// TestSessionSender checks the request of a batch, and which answers are final. A
// failure of the network or of the server never stops the records for good.
func TestSessionSender(t *testing.T) {
	t.Parallel()

	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	for name, tt := range map[string]struct {
		status int
		body   string
		ok     bool
		final  bool
	}{
		"taken":           {http.StatusNoContent, "", true, false},
		"no answer":       {0, "", false, false},
		"too many":        {http.StatusTooManyRequests, `{"code":"rate-limited","message":"m"}`, false, false},
		"unavailable":     {http.StatusServiceUnavailable, `{"code":"unavailable","message":"m"}`, false, false},
		"a load balancer": {http.StatusBadGateway, "<html>", false, false},
		"invalid":         {http.StatusBadRequest, `{"code":"invalid","message":"m"}`, false, true},
		"claim lost":      {http.StatusConflict, `{"code":"claim-lost","message":"m"}`, false, true},
		"bad proof":       {http.StatusUnauthorized, `{"code":"bad-proof","message":"m"}`, false, true},
		"another 200":     {http.StatusOK, "", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tr := &answerTransport{status: tt.status, body: tt.body, last: nil}
			client := &session.Client{
				Server: "https://dustpan.test", Transport: tr, Release: "0.4.0", Now: nil, StepUser: nil,
			}

			serr := runnerproxysvc.NewSessionSender(client, "rps-one", key).SendRecords(t.Context(), 7,
				[]jobproxy.Record{
					{
						ID:        1,
						Part:      jobproxy.PartStart,
						Time:      time.Time{},
						Operation: jobproxy.OperationPlan,
						Mode:      "",
						Method:    "",
						Host:      "a.example.com",
						Path:      "",
						Rule:      "",
						Reason:    jobproxy.RecordReasonNone,
						Status:    0,
						Bytes:     0,
					},
				})
			if (serr == nil) != tt.ok || errors.Is(serr, proxy.ErrRecordsRefused) != tt.final {
				t.Errorf("SendRecords = %v, want ok %t and final %t", serr, tt.ok, tt.final)
			}

			var body protocol.ProxyRecordsRequest
			if derr := json.Unmarshal(tr.last.Body, &body); derr != nil || len(body.Records) != 1 ||
				body.Records[0].Part != "start" || body.Records[0].Host != "a.example.com" {
				t.Errorf("body = %s, %v", tr.last.Body, derr)
			}

			if tr.last.Path != "/runner/v1/proxy/session/records/7" || tr.last.Header[protocol.HeaderProof] == "" {
				t.Errorf("request = %s with a proof %t", tr.last.Path, tr.last.Header[protocol.HeaderProof] != "")
			}
		})
	}
}

// brokenLog fails the write with the number fail, from 1.
type brokenLog struct {
	text         strings.Builder
	fail, writes int
}

func (b *brokenLog) Write(p []byte) (int, error) {
	b.writes++
	if b.writes == b.fail {
		return 0, net.ErrClosed
	}

	b.text.Write(p)

	return len(p), nil
}

// TestLogSinkWritesEachLineOnce checks that a batch that comes again after an
// error of the job log gives each line one time, and that the next batch starts
// at its first record.
//
// Guard under test: logged in logSink.
func TestLogSinkWritesEachLineOnce(t *testing.T) {
	t.Parallel()

	log := &brokenLog{text: strings.Builder{}, fail: 2, writes: 0}
	sink := runnerproxysvc.NewLogSinkForTest(t, log)
	batch := []proxy.Record{sinkRecord(1, "a.example.com"), sinkRecord(2, "b.example.com")}

	if err := sink(batch); err == nil {
		t.Error("Write = nil with a job log that fails")
	}

	for _, b := range [][]proxy.Record{batch, {sinkRecord(3, "c.example.com")}} {
		if err := sink(b); err != nil {
			t.Errorf("Write = %v", err)
		}
	}

	for _, host := range []string{"a.", "b.", "c."} {
		if got := strings.Count(log.text.String(), host); got != 1 {
			t.Errorf("%d lines of the host %s, want 1: %q", got, host, log.text.String())
		}
	}
}
