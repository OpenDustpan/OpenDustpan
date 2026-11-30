package runnerproxysvc_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

// TestBlockedLineHasHostAndPath checks the blocked line of a refused request:
// the host, the canonical path, one fixed reason, and nothing else.
//
// Guard under test: BlockedLine writes the path only when jobproxy.CanonicalPath
// accepts it, and only a reason of the fixed list. When the path check is
// removed, the case "raw non-canonical path" writes "/v1/../etc" and fails.
// When the reason list is removed, the case "reason with library text" writes
// the text and fails.
func TestBlockedLineHasHostAndPath(t *testing.T) {
	t.Parallel()

	forged := "\r\nblocked by the job proxy: forged"
	tests := []struct {
		name string
		rec  proxy.Record
		want string
	}{
		{
			"host and canonical path",
			recordOf("GET", testHost, "/v1/x", proxy.ReasonGuardRefused),
			blockedPrefix + "GET " + testHost + "/v1/x: guard-refused\n",
		},
		{
			"tunnel has a host and no path",
			recordOf("CONNECT", testHost, "", proxy.ReasonNoRuleHost),
			blockedPrefix + "CONNECT " + testHost + ": no-rule-host\n",
		},
		{
			"raw non-canonical path",
			recordOf("GET", testHost, "/v1/../etc", proxy.ReasonPathNotCanonical),
			blockedPrefix + "GET " + testHost + ": path-not-canonical\n",
		},
		{
			"encoded dot segment",
			recordOf("GET", testHost, "/v1/%2e%2e/etc", proxy.ReasonPathNotCanonical),
			blockedPrefix + "GET " + testHost + ": path-not-canonical\n",
		},
		{
			"line break in the path",
			recordOf("GET", testHost, "/v1/x"+forged, proxy.ReasonGuardRefused),
			blockedPrefix + "GET " + testHost + ": guard-refused\n",
		},
		{
			"line break in the host",
			recordOf("GET", "evil.example"+forged, "", proxy.ReasonGuardRefused),
			blockedPrefix + "GET -: guard-refused\n",
		},
		{
			"line break in the method",
			recordOf("GET\nX", testHost, "", proxy.ReasonGuardRefused),
			blockedPrefix + "- " + testHost + ": guard-refused\n",
		},
		{
			"reason with library text",
			recordOf("GET", testHost, "", proxy.Reason("lookup ns.internal.corp\r\nfailed")),
			blockedPrefix + "GET " + testHost + ": unknown\n",
		},
		{
			"no host",
			recordOf("CONNECT", "", "", proxy.ReasonBadTarget),
			blockedPrefix + "CONNECT -: bad-target\n",
		},
		{
			"query value in the path field",
			recordOf("GET", testHost, "/v1/x?token="+probeText, proxy.ReasonGuardRefused),
			blockedPrefix + "GET " + testHost + ": guard-refused\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, ok := runnerproxysvc.BlockedLine(tt.rec)
			if !ok || got != tt.want {
				t.Errorf("BlockedLine = %q, %v; want %q", got, ok, tt.want)
			}

			if strings.Count(got, "\n") != 1 || strings.ContainsRune(got, '\r') {
				t.Errorf("the line %q is not one line", got)
			}
		})
	}
}

// TestBlockedLineSkipsRequestThatPassed checks that a record with no reason
// writes no line.
func TestBlockedLineSkipsRequestThatPassed(t *testing.T) {
	t.Parallel()

	rec := recordOf("GET", testHost, "/v1/x", proxy.ReasonNone)
	rec.Allowed = true

	if line, ok := runnerproxysvc.BlockedLine(rec); ok {
		t.Errorf("a request that passed has the line %q", line)
	}
}

// TestBlockedLineHoldsNoSecret is the denial-entry test of the guards: a
// refused request that carries a credential in its header, its query and its
// body writes one line, and the line holds none of them.
func TestBlockedLineHoldsNoSecret(t *testing.T) {
	t.Parallel()

	res := answering([]string{"10.0.0.1"}, testHost)
	r := start(t, assignment(inspectRule(testHost, 443)), res)

	tc, err := r.tlsToProxy(t, testHost)
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}

	req := "POST /v1/x?token=" + probeText + " HTTP/1.1\r\nHost: " + testHost + "\r\n" +
		"Authorization: Bearer " + probeText + "\r\nX-Api-Key: " + probeText + "\r\n" +
		"Content-Length: 4\r\n\r\nbody"

	// The rule allows GET only, so the proxy refuses the POST.
	if got := rawGet(t, tc, req); got != http.StatusForbidden {
		t.Fatalf("status %d, want 403", got)
	}

	text := r.log.waitLine(t, blockedPrefix+"POST "+testHost+"/v1/x: no-rule-matched")

	for _, bad := range []string{probeText, "token", "Bearer", "Authorization", "X-Api-Key", "body", "10.0.0.1"} {
		if strings.Contains(text, bad) {
			t.Errorf("the job log holds %q: %q", bad, text)
		}
	}

	if strings.Count(text, "\n") != 1 {
		t.Errorf("the job log holds more than one line: %q", text)
	}
}

type failingWriter struct{}

var errJobLog = errors.New("the job log is full")

func (failingWriter) Write([]byte) (int, error) { return 0, errJobLog }

// TestBlockedLogFailsClosed checks that a job log that does not take a line
// gives an error to the job proxy, which then keeps the record, and that a
// missing job log is refused at the constructor.
func TestBlockedLogFailsClosed(t *testing.T) {
	t.Parallel()

	if l, err := runnerproxysvc.NewBlockedLog(nil); !errors.Is(err, runnerproxysvc.ErrNoLog) || l != nil {
		t.Errorf("NewBlockedLog(nil) = %v, %v; want ErrNoLog", l, err)
	}

	l, err := runnerproxysvc.NewBlockedLog(failingWriter{})
	if err != nil {
		t.Fatal(err)
	}

	refused := recordOf("GET", testHost, "", proxy.ReasonGuardRefused)
	if err := l.Write(refused); !errors.Is(err, errJobLog) {
		t.Errorf("Write = %v, want the error of the writer", err)
	}

	passed := recordOf("GET", testHost, "", proxy.ReasonNone)
	if err := l.Write(passed); err != nil {
		t.Errorf("a request that passed gave the error %v", err)
	}
}
