package runnerproxysvc_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// sentBatch is one call of a sender.
type sentBatch struct {
	seq     int
	records []proxyrecord.Record
}

// fakeSender keeps the batches. It answers the first calls with errs, and then
// takes each batch.
type fakeSender struct {
	mu   sync.Mutex
	errs []error
	sent []sentBatch
	// ends are the end marks.
	ends []sentEnd
}

// sentEnd is one call of EndRecords.
type sentEnd struct {
	batches int
	missing int64
}

func (s *fakeSender) EndRecords(_ context.Context, batches int, missing int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.ends = append(s.ends, sentEnd{batches: batches, missing: missing})

	return nil
}

// newSender returns a sender that answers its first calls with errs.
func newSender(errs ...error) *fakeSender {
	return &fakeSender{mu: sync.Mutex{}, errs: errs, sent: nil, ends: nil}
}

func (s *fakeSender) SendRecords(_ context.Context, seq int, records []proxyrecord.Record) error {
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
	r.ID, r.Part, r.Operation = id, proxyrecord.PartRefused, jobproxy.OperationPlan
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

// TestRecordSenderRefused checks that a final error reaches the core, that the job log names
// it only after the core stopped, and that the end of the phase has no line.
func TestRecordSenderRefused(t *testing.T) {
	t.Parallel()

	log := &strings.Builder{}
	sink := runnerproxysvc.NewServerSinkForTest(t, log, newSender(proxy.ErrRecordsRefused))

	if err := sink([]proxy.Record{sinkRecord(1, "a.example.com")}); !errors.Is(err, proxy.ErrRecordsRefused) {
		t.Errorf("Write = %v, want %v", err, proxy.ErrRecordsRefused)
	}

	if log.Len() != 0 {
		t.Errorf("the job log before the stop = %q, want nothing", log)
	}

	if err := runnerproxysvc.StoppedForTest(log, proxy.ErrRecordsEnded); err != nil || log.Len() != 0 {
		t.Errorf("Stopped at the end of the phase = %v with the job log %q, want nothing", err, log)
	}

	if err := runnerproxysvc.StoppedForTest(log, proxy.ErrRecordsRefused); err != nil {
		t.Errorf("Stopped = %v", err)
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

	_, err := proxyrecord.NewRecordBatch(got)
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
		if !proxyrecord.RecordReason(r).Valid() {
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
		"key expired":      {http.StatusUnauthorized, `{"code":"key-expired","message":"m"}`, false, proxy.ErrRecordsRefused},
		"old version":      {http.StatusUpgradeRequired, `{"code":"version-unsupported","message":"m"}`, false, proxy.ErrRecordsRefused},
		"gone":             {http.StatusGone, `{"code":"gone","message":"m"}`, false, proxy.ErrRecordsRefused},
		"another code":     {http.StatusForbidden, `{"code":"blocked","message":"m"}`, false, nil},
		"newer client":     {http.StatusUpgradeRequired, `{"code":"version-ahead","message":"m"}`, false, nil},
		"another 200":      {http.StatusOK, "", false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tr := &answerTransport{status: tt.status, body: tt.body, last: nil}
			client := &session.Client{
				Server: "https://dustpan.test", Transport: tr, Release: "0.4.0", Now: nil, StepUser: nil,
			}

			serr := runnerproxysvc.NewSessionSender(client, "rps-one", key).SendRecords(t.Context(), 7,
				[]proxyrecord.Record{
					{
						ID:        1,
						Part:      proxyrecord.PartStart,
						Time:      time.Time{},
						Operation: proxyrecord.Operation(jobproxy.OperationPlan),
						Mode:      "",
						Method:    "",
						Host:      "a.example.com",
						Path:      "",
						Rule:      "",
						Reason:    proxyrecord.RecordReasonNone,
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

// TestSessionSenderEnds checks the request of the end mark, and its final answers.
func TestSessionSenderEnds(t *testing.T) {
	t.Parallel()

	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	for body, want := range map[string]error{
		`{"code":"claim-lost","message":"m"}`: proxy.ErrRecordsEnded,
		`{"code":"conflict","message":"m"}`:   proxy.ErrRecordsRefused,
		// Another batch can still pass, so this code is not a final error.
		`{"code":"request-after-end","message":"m"}`: proxy.ErrRecordsLate,
	} {
		tr := &answerTransport{status: http.StatusConflict, body: body, last: nil}
		client := &session.Client{
			Server: "https://dustpan.test", Transport: tr, Release: "0.4.0", Now: nil, StepUser: nil,
		}

		wantFinal(t, runnerproxysvc.NewSessionSender(client, "rps-one", key).EndRecords(t.Context(), 7, 12), want)

		if got := string(tr.last.Body); got != `{"records":[],"last":{"missing":12}}` ||
			tr.last.Path != "/runner/v1/proxy/session/records/7" {
			t.Errorf("request = %s %s, want the mark with the number 7", tr.last.Path, got)
		}
	}
}

// wantFinal checks that err is the final error want, or no final error for nil.
func wantFinal(t *testing.T, err, want error) {
	t.Helper()

	for _, final := range []error{proxy.ErrRecordsRefused, proxy.ErrRecordsEnded, proxy.ErrRecordsLate} {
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

	status, err := connectVia(t.Context(), proxyAt{addr: r.addr, socket: "", auth: basicOf(testCredential)}, address)
	if err != nil {
		t.Fatal(err)
	}

	return status
}

// TestServerConnectionSendsTheRecords checks the wiring of the job proxy: a connection to
// the server passes while a record waits, and the sender gets each record.
//
// Guards under test: serverSink and Server in coreConfig.
func TestServerConnectionSendsTheRecords(t *testing.T) {
	t.Parallel()

	sender := newSender()
	r, server := serverProxy(t, sender)

	for _, host := range []string{"one.example", "two.example"} {
		if status := connectTo(t, r, host+":443"); status != http.StatusForbidden {
			t.Errorf("CONNECT %s = %d, want 403", host, status)
		}
	}

	if status := connectTo(t, r, server); status != http.StatusOK {
		t.Errorf("CONNECT to the server = %d, want 200", status)
	}

	if err := r.srv.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}

	if got := sender.hosts(); !strings.HasPrefix(got, "one.example two.example") {
		t.Errorf("hosts = %q, want both refused ones first", got)
	}
}

// TestRecordsAfterTheLastTime checks the answer claim-lost, which comes when the server
// takes no more records of the phase. The job log has no line, because the phase is over.
// Close names the lost record, also for a connection to the server.
//
// Guard under test: ErrRecordsEnded in serverSink and in the queue.
func TestRecordsAfterTheLastTime(t *testing.T) {
	t.Parallel()

	sender := newSender(proxy.ErrRecordsEnded)
	r, server := serverProxy(t, sender)

	if status := connectTo(t, r, server); status != http.StatusOK {
		t.Errorf("CONNECT to the server = %d, want 200", status)
	}

	if err := r.srv.Close(); !errors.Is(err, proxy.ErrRecordsLost) {
		t.Errorf("Close = %v, want %v", err, proxy.ErrRecordsLost)
	}

	if got := r.log.text(); got != "" || sender.hosts() == "" {
		t.Errorf("job log = %q after records of %q, want nothing", got, sender.hosts())
	}
}

// TestRefusedRecordsStopTheJob checks that no request to another host passes after the
// server refused the records for good, that a tunnel to the server does, so that the job
// can save its state, and that the job log says why.
func TestRefusedRecordsStopTheJob(t *testing.T) {
	t.Parallel()

	sender := newSender(&runnerproxysvc.OpenError{Code: protocol.ErrorInvalid})
	sender.errs[0] = errors.Join(proxy.ErrRecordsRefused, sender.errs[0])
	r, server := serverProxy(t, sender)

	if status := connectTo(t, r, "one.example:443"); status != http.StatusForbidden {
		t.Errorf("CONNECT = %d, want 403", status)
	}

	line := blockedPrefix + "- -: records-unavailable: invalid\n"

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	for !strings.Contains(r.log.text(), line) {
		if ctx.Err() != nil {
			t.Fatalf("job log = %q, want the line %q", r.log.text(), line)
		}

		runtime.Gosched()
	}

	for address, want := range map[string]int{
		server: http.StatusOK, "two.example:443": http.StatusServiceUnavailable,
	} {
		if status := connectTo(t, r, address); status != want {
			t.Errorf("CONNECT %s after the refusal = %d, want %d", address, status, want)
		}
	}

	if err := r.srv.Close(); !errors.Is(err, proxy.ErrRecordsLost) {
		t.Errorf("Close = %v, want %v", err, proxy.ErrRecordsLost)
	}
}

// TestOnlyTheServerPassesWhenTheLogSaysStopped checks the order of the stop and its line: the
// test holds the write of the line. Only the tunnel to the server passes then.
//
// Guard under test: write calls Stopped after it set the final error.
func TestOnlyTheServerPassesWhenTheLogSaysStopped(t *testing.T) {
	t.Parallel()

	sender := newSender(proxy.ErrRecordsRefused)
	r, server := serverProxy(t, sender)
	answers := make(chan string, 1)

	r.log.runBefore(func(text string) {
		if !strings.Contains(text, string(proxy.ReasonRecordsUnavailable)) {
			return
		}

		got := make([]string, 0, 2)

		for _, address := range []string{server, "two.example:443"} {
			at := proxyAt{addr: r.addr, socket: "", auth: basicOf(testCredential)}
			status, err := connectVia(t.Context(), at, address)
			got = append(got, fmt.Sprintf("%d %v", status, err))
		}

		answers <- strings.Join(got, ", ")
	})

	if status := connectTo(t, r, "one.example:443"); status != http.StatusForbidden {
		t.Errorf("CONNECT = %d, want 403", status)
	}

	ctx, cancel := context.WithTimeout(t.Context(), ioWait)
	defer cancel()

	select {
	case got := <-answers:
		if want := "200 <nil>, 503 <nil>"; got != want {
			t.Errorf("CONNECT to the server and to a host before the line = %s, want %s", got, want)
		}
	case <-ctx.Done():
		t.Error("the job log got no line for the refused records")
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

// hangingSender answers only when its context ends.
type hangingSender struct{}

func (hangingSender) EndRecords(ctx context.Context, _ int, _ int64) error {
	<-ctx.Done()

	return fmt.Errorf("no answer: %w", ctx.Err())
}

func (hangingSender) SendRecords(ctx context.Context, _ int, _ []proxyrecord.Record) error {
	<-ctx.Done()

	return fmt.Errorf("no answer: %w", ctx.Err())
}

// TestASendEnds checks that a server that does not answer cannot hold the sink, and that
// the error is not final.
//
// Guard under test: sendTimeout.
func TestASendEnds(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		sink := runnerproxysvc.NewServerSinkForTest(t, &strings.Builder{}, hangingSender{})

		err := sink([]proxy.Record{sinkRecord(1, "a.example.com")})
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, proxy.ErrRecordsRefused) {
			t.Errorf("Write = %v, want %v and no final error", err, context.DeadlineExceeded)
		}
	})
}
