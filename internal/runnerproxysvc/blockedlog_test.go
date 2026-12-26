package runnerproxysvc_test

import (
	"bytes"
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
			"TLS version refusal",
			recordOf("GET", testHost+":443", "/v1", proxy.ReasonTLSVersion),
			blockedPrefix + "GET " + testHost + ":443/v1: tls-version-refused --tls12-destinations\n",
		},
		{
			"forged TLS port",
			recordOf("GET", testHost+":443"+forged, "", proxy.ReasonTLSVersion),
			blockedPrefix + "GET -: tls-version-refused --tls12-destinations\n",
		},
		{
			"forged TLS host",
			recordOf("GET", testHost+forged+":443", "", proxy.ReasonTLSVersion),
			blockedPrefix + "GET -: tls-version-refused --tls12-destinations\n",
		},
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
			"lone carriage return in the host",
			recordOf("GET", "evil.example\rforged", "", proxy.ReasonGuardRefused),
			blockedPrefix + "GET -: guard-refused\n",
		},
		{
			"lone carriage return in the method",
			recordOf("GET\rX", testHost, "", proxy.ReasonGuardRefused),
			blockedPrefix + "- " + testHost + ": guard-refused\n",
		},
		{
			// Guard: safeHost refuses a control byte in an IPv6 zone. Without
			// the check, ParseAddr accepts the zone and the line breaks.
			"line break in the IPv6 zone",
			recordOf("CONNECT", "fe80::1%a"+forged, "", proxy.ReasonGuardRefused),
			blockedPrefix + "CONNECT -: guard-refused\n",
		},
		{
			"control byte in the IPv6 zone",
			recordOf("CONNECT", "fe80::1%a\x00b", "", proxy.ReasonGuardRefused),
			blockedPrefix + "CONNECT -: guard-refused\n",
		},
		{
			"plain IPv6 zone",
			recordOf("CONNECT", "fe80::1%eth0", "", proxy.ReasonGuardRefused),
			blockedPrefix + "CONNECT fe80::1%eth0: guard-refused\n",
		},
		{
			"reason with library text",
			recordOf("GET", testHost, "", proxy.Reason("lookup ns.internal.corp\r\nfailed")),
			blockedPrefix + "GET " + testHost + ": unknown\n",
		},
		{
			"records that the server does not take",
			recordOf("GET", testHost, "", proxy.ReasonRecordsUnavailable),
			blockedPrefix + "GET " + testHost + ": records-unavailable\n",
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

// TestBlockedLogDeniesHostWithControlZone is the denial-entry test of the zone
// check: a refusal with a hostile zone writes one line with the fixed unknown
// host, and the hostile text is not in the job log.
func TestBlockedLogDeniesHostWithControlZone(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	l, err := runnerproxysvc.NewBlockedLog(&buf)
	if err != nil {
		t.Fatal(err)
	}

	rec := recordOf("CONNECT", "fe80::1%a\r\nblocked by the job proxy: forged", "", proxy.ReasonGuardRefused)
	if err := l.Write(rec); err != nil {
		t.Fatal(err)
	}

	want := blockedPrefix + "CONNECT -: guard-refused\n"
	if buf.String() != want {
		t.Errorf("job log %q, want %q", buf.String(), want)
	}
}

// TestSafePathByteCheck is the removal test of the byte check of the path in
// safePath. The canonical check accepts each path here, as if it failed, so
// only the byte check stands between a hostile path and the job log. Without
// the byte check, each hostile row comes back as it is.
func TestSafePathByteCheck(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		path string
		want string
	}{
		{name: "printable path", path: "/v2/library", want: "/v2/library"},
		{name: "line feed", path: "/a\nblocked by the job proxy: forged", want: ""},
		{name: "carriage return", path: "/a\r", want: ""},
		{name: "space", path: "/a b", want: ""},
		{name: "NUL", path: "/a\x00", want: ""},
		{name: "DEL", path: "/a\x7f", want: ""},
		{name: "byte above ASCII", path: "/a\xc3\xa9", want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := runnerproxysvc.SafePathWithBrokenCanon(tc.path); got != tc.want {
				t.Errorf("safePath(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

// TestBlockedLogLimit checks the limit of lines: guard "per-job limit of
// blocked lines". More refusals than the limit give the limit lines and one
// summary line. Without the limit, the log holds every line and no summary.
func TestBlockedLogLimit(t *testing.T) {
	t.Parallel()

	const limit = 3

	var buf bytes.Buffer

	l, err := runnerproxysvc.NewBlockedLogWithLimit(&buf, limit)
	if err != nil {
		t.Fatal(err)
	}

	for range limit + 5 {
		if err := l.Write(recordOf("GET", testHost, "/v1/x", proxy.ReasonGuardRefused)); err != nil {
			t.Fatal(err)
		}
	}

	line := blockedPrefix + "GET " + testHost + "/v1/x: guard-refused\n"
	want := strings.Repeat(line, limit) + blockedPrefix + "limit reached\n"

	if buf.String() != want {
		t.Errorf("job log %q, want %q", buf.String(), want)
	}

	if runnerproxysvc.LimitLine != blockedPrefix+"limit reached\n" {
		t.Errorf("LimitLine = %q", runnerproxysvc.LimitLine)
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
