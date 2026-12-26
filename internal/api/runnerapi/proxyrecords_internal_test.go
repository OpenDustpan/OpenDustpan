package runnerapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/proxysessionsvc"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// noRecorder is a recorder that no call may reach.
type noRecorder struct{ job.CheckedRecorder }

// noOperations are operations that no call may reach.
type noOperations struct{ durable.Store }

// bareCall returns a handler with only a logger, and the call of a session of
// the kind.
func bareCall(kind runner.SessionKind) (*Handler, *call) {
	h, c := new(Handler), new(call)
	h.logger, c.session.Kind = slog.New(slog.DiscardHandler), kind

	return h, c
}

// TestProxyRecordsChecksTheKind gives the handler a launcher session directly,
// as if the check of the route failed.
//
// Guard under test: the check of the session kind in proxyRecords.
func TestProxyRecordsChecksTheKind(t *testing.T) {
	t.Parallel()

	for _, kind := range []runner.SessionKind{runner.SessionKindLauncher, "", "other"} {
		h, c := bareCall(kind)
		h.recorder = noRecorder{CheckedRecorder: nil}

		w := httptest.NewRecorder()

		h.proxyRecords(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody), c)

		if w.Code != http.StatusForbidden || !bytes.Contains(w.Body.Bytes(), []byte(protocol.ErrorWrongSessionKind)) {
			t.Errorf("a session of kind %q = %d %s, want 403 %s", kind, w.Code, w.Body, protocol.ErrorWrongSessionKind)
		}
	}
}

// TestProxyRecordsNeedsARecorder checks that a server that stores no records
// refuses the batch.
//
// Guard under test: the check of the recorder in proxyRecords.
func TestProxyRecordsNeedsARecorder(t *testing.T) {
	t.Parallel()

	h, c := bareCall(runner.SessionKindProxy)
	h.operations = noOperations{Store: nil}

	w := httptest.NewRecorder()

	h.proxyRecords(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody), c)

	if w.Code != http.StatusNotFound {
		t.Errorf("answer = %d %s, want 404", w.Code, w.Body)
	}
}

// TestOpenProxyLogChecksTheDigest checks that a digest with no prefix opens no
// proxy log.
//
// Guard under test: the check of the prefix in openProxyLog.
func TestOpenProxyLogChecksTheDigest(t *testing.T) {
	t.Parallel()

	h, _ := bareCall(runner.SessionKindProxy)
	h.recorder = noRecorder{CheckedRecorder: nil}

	for _, digest := range []string{"", strings.Repeat("a", 64), "sha512:" + strings.Repeat("a", 64)} {
		if err := h.openProxyLog(t.Context(), new(sessionPhase), "rps-one", digest); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("digest %q = %v, want %v", digest, err, job.ErrInvalid)
		}
	}
}

// TestReadProxyRecordsBeforeTheConversion checks that a long list stops in the
// handler, and not only in proxyrecord.NewRecordBatch.
//
// Guard under test: the limit of the records in readProxyRecords.
func TestReadProxyRecordsBeforeTheConversion(t *testing.T) {
	t.Parallel()

	body, err := json.Marshal(protocol.ProxyRecordsRequest{
		Records: make([]protocol.ProxyRecord, protocol.MaxProxyRecords+1), Last: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	const want = "a batch has 1 to 1000 proxy records"

	if _, refused := readProxyRecords("0", body); refused == nil || refused.message != want {
		t.Errorf("refusal = %v, want %q", refused, want)
	}
}

// TestReadProxyRecordsTakesTheProtocolType checks that the server takes what the job proxy
// encodes, also when each optional value is empty, and that it knows each field of a request.
func TestReadProxyRecordsTakesTheProtocolType(t *testing.T) {
	t.Parallel()

	body, err := json.Marshal(protocol.ProxyRecordsRequest{Records: []protocol.ProxyRecord{{
		ID: 1, Part: "end", Time: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC), Operation: "plan",
		Mode: "", Method: "", Host: "", Path: "", Rule: "", Reason: "", Status: 0, Bytes: 0,
	}}, Last: nil})
	if err != nil {
		t.Fatal(err)
	}

	if in, refused := readProxyRecords("0", body); refused != nil || in.ignored != 0 {
		t.Errorf("batch = %+v, %v, want no refusal and no unknown field", in, refused)
	}

	server, wire := reflect.TypeFor[recordsBody](), reflect.TypeFor[protocol.ProxyRecordsRequest]()
	if server.NumField() != wire.NumField() {
		t.Errorf("the server reads %d fields of a request, and the protocol has %d", server.NumField(), wire.NumField())
	}
}

// TestOpenProxySessionNeedsARecorder checks that a server that stores no records
// opens no proxy session.
//
// Guard under test: the check of the recorder in openProxySession.
func TestOpenProxySessionNeedsARecorder(t *testing.T) {
	t.Parallel()

	h, c := bareCall(runner.SessionKindProxy)
	h.proxies, h.operations = new(proxysessionsvc.Service), noOperations{Store: nil}
	// The next check would refuse a step user with another status.
	c.handoff.StepUser = []byte("{}")

	w := httptest.NewRecorder()

	h.openProxySession(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody), c)

	if w.Code != http.StatusNotFound {
		t.Errorf("answer = %d %s, want 404", w.Code, w.Body)
	}
}

// TestServerHost checks the host of the server for the tunnel rule: it has the port
// when that is not 443, so that the job proxy knows a connection to the server.
func TestServerHost(t *testing.T) {
	t.Parallel()

	for server, want := range map[string]string{
		"https://dustpan.test":       "dustpan.test",
		"https://dustpan.test:443":   "dustpan.test",
		"https://dustpan.test:9443":  "dustpan.test:9443",
		"http://dustpan.test":        "dustpan.test:80",
		"https://[2001:db8::1]:8443": "[2001:db8::1]:8443",
		"://":                        "",
	} {
		h, _ := bareCall(runner.SessionKindProxy)
		h.serverURL = server

		if got := h.serverHost(); got != want {
			t.Errorf("serverHost of %q = %q, want %q", server, got, want)
		}
	}
}
