package runnerproxysvc_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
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

	if want := "blocked by the job proxy: - -: records-unavailable: unknown\n"; log.String() != want {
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
		final  error
	}{
		"taken":            {http.StatusNoContent, "", true, nil},
		"no answer":        {0, "", false, nil},
		"too many":         {http.StatusTooManyRequests, `{"code":"rate-limited","message":"m"}`, false, nil},
		"unavailable":      {http.StatusServiceUnavailable, `{"code":"unavailable","message":"m"}`, false, nil},
		"a load balancer":  {http.StatusBadGateway, "<html>", false, nil},
		"a 403 of a proxy": {http.StatusForbidden, "<html>", false, nil},
		"a 404 of a proxy": {http.StatusNotFound, "", false, nil},
		"invalid":          {http.StatusBadRequest, `{"code":"invalid","message":"m"}`, false, proxy.ErrRecordsRefused},
		"claim lost":       {http.StatusConflict, `{"code":"claim-lost","message":"m"}`, false, proxy.ErrRecordsEnded},
		"conflict":         {http.StatusConflict, `{"code":"conflict","message":"m"}`, false, proxy.ErrRecordsRefused},
		"wrong kind":       {http.StatusForbidden, `{"code":"wrong-session-kind","message":"m"}`, false, proxy.ErrRecordsRefused},
		"bad proof":        {http.StatusUnauthorized, `{"code":"bad-proof","message":"m"}`, false, nil},
		"another 200":      {http.StatusOK, "", false, nil},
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
			if (serr == nil) != tt.ok {
				t.Errorf("SendRecords = %v, want ok %t", serr, tt.ok)
			}

			wantFinal(t, serr, tt.final)

			wantBatchRequest(t, tr.last)
		})
	}
}

// wantFinal checks that err is the final error want, or no final error for nil.
func wantFinal(t *testing.T, err, want error) {
	t.Helper()

	for _, final := range []error{proxy.ErrRecordsRefused, proxy.ErrRecordsEnded} {
		if errors.Is(err, final) != errors.Is(want, final) {
			t.Errorf("SendRecords = %v, want the final error %v", err, want)
		}
	}
}

// wantBatchRequest checks the request of batch 7 with the start of a request to
// a.example.com.
func wantBatchRequest(t *testing.T, req *session.Request) {
	t.Helper()

	var body protocol.ProxyRecordsRequest
	if err := json.Unmarshal(req.Body, &body); err != nil || len(body.Records) != 1 ||
		body.Records[0].Part != "start" || body.Records[0].Host != "a.example.com" {
		t.Errorf("body = %s, %v", req.Body, err)
	}

	if req.Path != "/runner/v1/proxy/session/records/7" || req.Header[protocol.HeaderProof] == "" {
		t.Errorf("request = %s with a proof %t", req.Path, req.Header[protocol.HeaderProof] != "")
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

// hosts returns the hosts of all the records that the sender got.
func (s *fakeSender) hosts() string {
	var hosts []string

	for _, b := range s.batches() {
		for i := range b.records {
			hosts = append(hosts, b.records[i].Host)
		}
	}

	return strings.Join(hosts, " ")
}

// serverProxy starts a job proxy with sender. Its server is a target on the
// loopback address. It returns the job proxy and the address of the server.
func serverProxy(t *testing.T, sender runnerproxysvc.RecordSender) (*running, string) {
	t.Helper()

	a := assignment(inspectRule(testHost, 443))
	a.ServerHost = net.JoinHostPort(serverName, strconv.Itoa(newTarget(t, "").port))

	return startLoopbackWith(t, &runnerproxysvc.Config{
		TLS: tlspolicy.Policy{}, Assignment: a, Upstream: nil, Records: sender, Log: nil,
		Resolver: answering([]string{"127.0.0.1"}, serverName),
	}), a.ServerHost
}

// connectTo sends one CONNECT to the job proxy and closes the connection.
func connectTo(t *testing.T, r *running, address string) int {
	t.Helper()

	status, err := connectVia(t.Context(), proxyAt{addr: r.addr, auth: basicOf(testCredential)}, address)
	if err != nil {
		t.Fatal(err)
	}

	return status
}

// TestServerGetsTheRecordsFirst checks the wiring of the job proxy: the sender
// has each record of a step before a connection to the server opens.
//
// Guards under test: serverSink and Barrier in coreConfig.
func TestServerGetsTheRecordsFirst(t *testing.T) {
	t.Parallel()

	sender := newSender()
	r, server := serverProxy(t, sender)

	// The second record waits for the interval after the first one.
	for _, host := range []string{"one.example", "two.example"} {
		if status := connectTo(t, r, host+":443"); status != http.StatusForbidden {
			t.Errorf("CONNECT %s = %d, want 403", host, status)
		}
	}

	if status := connectTo(t, r, server); status != http.StatusOK {
		t.Errorf("CONNECT to the server = %d, want 200", status)
	}

	if got := sender.hosts(); !strings.HasPrefix(got, "one.example two.example") {
		t.Errorf("hosts at the connection to the server = %q, want both refused ones", got)
	}
}

// TestCleanEndOfAPhase checks that the answer claim-lost to the records of the
// connection that ended the phase is no failure: the job log has no line, and
// Close gives no error.
//
// Guard under test: ErrRecordsEnded in serverSink and in the queue.
func TestCleanEndOfAPhase(t *testing.T) {
	t.Parallel()

	sender := newSender(proxy.ErrRecordsEnded)
	r, server := serverProxy(t, sender)

	if status := connectTo(t, r, server); status != http.StatusOK {
		t.Errorf("CONNECT to the server = %d, want 200", status)
	}

	if err := r.srv.Close(); err != nil {
		t.Errorf("Close = %v, want nil", err)
	}

	if got := r.log.text(); got != "" || sender.hosts() == "" {
		t.Errorf("job log = %q after records of %q, want nothing", got, sender.hosts())
	}
}

// TestRefusedRecordsKeepTheServer checks that a job whose records the server
// refuses can still report its end, and that its other requests stop.
func TestRefusedRecordsKeepTheServer(t *testing.T) {
	t.Parallel()

	sender := newSender(&runnerproxysvc.OpenError{Code: protocol.ErrorInvalid})
	sender.errs[0] = errors.Join(proxy.ErrRecordsRefused, sender.errs[0])
	r, server := serverProxy(t, sender)

	if status := connectTo(t, r, "one.example:443"); status != http.StatusForbidden {
		t.Errorf("CONNECT = %d, want 403", status)
	}

	if status := connectTo(t, r, server); status != http.StatusOK {
		t.Errorf("CONNECT to the server = %d, want 200", status)
	}

	if status := connectTo(t, r, "two.example:443"); status != http.StatusServiceUnavailable {
		t.Errorf("CONNECT after the refusal = %d, want 503", status)
	}

	if want := blockedPrefix + "- -: records-unavailable: invalid\n"; !strings.Contains(r.log.text(), want) {
		t.Errorf("job log = %q, want the line %q", r.log.text(), want)
	}

	if err := r.srv.Close(); !errors.Is(err, proxy.ErrRecordsLost) {
		t.Errorf("Close = %v, want %v", err, proxy.ErrRecordsLost)
	}
}

// TestRefusedRecordsLine checks that the limit of blocked lines does not hide the
// line for the refused records, and that no hostile code is in it.
//
// Guards under test: recordsRefused has no limit, and safeCode.
func TestRefusedRecordsLine(t *testing.T) {
	t.Parallel()

	for code, want := range map[string]string{
		"invalid": "invalid", "": "unknown", "a\nforged": "unknown", "UPPER": "unknown",
		strings.Repeat("a", 33): "unknown",
	} {
		log := &strings.Builder{}

		if err := runnerproxysvc.RecordsRefusedForTest(log, code); err != nil {
			t.Fatal(err)
		}

		if got := log.String(); got != blockedPrefix+"- -: records-unavailable: "+want+"\n" {
			t.Errorf("code %q: line = %q, want %s", code, got, want)
		}
	}
}
