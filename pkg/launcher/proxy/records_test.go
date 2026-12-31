package proxy_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

// fullRequest is a plain request that ends at once and leaves one record.
const fullRequest = "http://nohost.example.com/x"

// TestRecordsFullRefusesRequests is the record layer on its own: with the
// sink down and the buffer full, the next request is refused.
func TestRecordsFullRefusesRequests(t *testing.T) {
	t.Parallel()

	e := newEnv(t, withBuffer(2))
	e.sink.fail.Store(true)

	// A request needs two free places and then keeps one.
	if status := plainStatus(t, e, fullRequest); status != http.StatusForbidden {
		t.Fatalf("status %d, want 403", status)
	}

	// Each of them gives back the place that it took: otherwise the proxy takes no
	// request at the end of the test.
	for range 3 {
		if status := plainStatus(t, e, fullRequest); status != http.StatusServiceUnavailable {
			t.Errorf("status %d, want 503 with a full buffer", status)
		}
	}

	// A CONNECT is refused too, and nothing reaches the host.
	c := dialRaw(t, e.addr)
	send(t, c, "CONNECT "+testHost+":"+portOf(e)+" HTTP/1.1\r\nHost: "+testHost+"\r\n\r\n")

	if rep, _ := readReply(newReader(c)); rep.status != http.StatusServiceUnavailable {
		t.Errorf("CONNECT status %d, want 503 with a full buffer", rep.status)
	}

	if got := e.up.requests(); len(got) != 0 {
		t.Errorf("the host got %d requests", len(got))
	}

	e.sink.fail.Store(false)

	for _, r := range e.sink.waitFor(t, 1) {
		if r.Job != "job-1" || r.Phase != "plan" || r.Unit != "acme/payments" || r.Operation != jobproxy.OperationPlan {
			t.Errorf("record %+v lacks the job fields", r)
		}
	}

	awaitAccepted(t, e)

	if err := e.p.Close(); !errors.Is(err, proxy.ErrRecordsLost) {
		t.Errorf("Close = %v, want %v", err, proxy.ErrRecordsLost)
	}
}

// awaitAccepted waits until the proxy takes requests again.
func awaitAccepted(t *testing.T, e *env) {
	t.Helper()

	status := 0

	if !poll(t, func() bool {
		status = plainStatus(t, e, fullRequest)

		return status == http.StatusForbidden
	}) {
		t.Fatalf("requests stay refused after the sink is back: status %d", status)
	}
}

// TestRecordFields guards the fields of a record. A new field must be a
// decision of the owner: a record never holds a header, a body, a query
// value, a credential or a library error text.
func TestRecordFields(t *testing.T) {
	t.Parallel()

	want := []string{
		"ID", "Part", "Job", "Phase", "Unit", "Operation", "Mode", "Method", "Host", "Path",
		"RuleID", "Allowed", "Reason", "Status", "Bytes", "Time",
	}

	typ := reflect.TypeFor[proxy.Record]()
	got := make([]string, 0, typ.NumField())

	for f := range typ.Fields() {
		got = append(got, f.Name)
	}

	if !slices.Equal(got, want) {
		t.Errorf("record fields %v, want %v", got, want)
	}
}

// TestRecordHoldsNoQueryOrHeader checks that a request with a query value
// and a header leaves a record with neither.
func TestRecordHoldsNoQueryOrHeader(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	c, br := e.rawTLS(t)

	rawRequest(
		t,
		c,
		br,
		"GET /v1/x?secretquery=hidden-value HTTP/1.1\r\n"+hostHeader(e)+"X-Private: hidden-header\r\n\r\n",
	)

	for _, r := range e.sink.waitFor(t, 1) {
		text := fmt.Sprintf("%+v", r)
		if strings.Contains(text, "hidden") || strings.Contains(text, "secretquery") {
			t.Errorf("record %+v holds a query value or a header", r)
		}
	}
}

// zeroRenderedProxy builds a proxy with the zero rendered rules.
func zeroRenderedProxy(t *testing.T, s *sink) (*proxy.Proxy, net.Listener) {
	t.Helper()

	p, err := proxy.New(baseConfig(s))
	if err != nil {
		t.Fatal(err)
	}

	l := listenLoopback(t)
	done := make(chan struct{})

	go func() {
		defer close(done)

		if serr := p.Serve(l); serr != nil {
			t.Errorf("Serve: %v", serr)
		}
	}()

	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}

		<-done
	})

	return p, l
}

// TestZeroRenderedAllowsNothing is the fail closed layer: the zero rendered
// rules allow no CONNECT and no plain request.
func TestZeroRenderedAllowsNothing(t *testing.T) {
	t.Parallel()

	s := newSink()
	_, l := zeroRenderedProxy(t, s)

	for _, target := range []string{testHost + ":443", "other.example:443"} {
		c := dialRaw(t, l.Addr().String())
		send(t, c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")

		if rep, _ := readReply(newReader(c)); rep.status != http.StatusForbidden {
			t.Errorf("CONNECT %s: status %d, want 403", target, rep.status)
		}
	}

	for _, r := range s.waitFor(t, 2) {
		if r.Allowed || r.Reason != proxy.ReasonNoRuleHost {
			t.Errorf("record %+v, want a no-rule-host denial", r)
		}
	}
}

// TestPlainCredentialLayer is the check against a credential over plain HTTP,
// on its own: it runs below jobproxy.Match, as if Match had allowed the
// request.
func TestPlainCredentialLayer(t *testing.T) {
	t.Parallel()

	p, err := proxy.New(baseConfig(newSink()))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})

	for _, c := range [][2]string{{"tok", ""}, {"", "cert"}, {"tok", "cert"}} {
		status, reason := proxy.ProbeBuildPlain(p, c[0], c[1])
		if status != http.StatusForbidden || reason != proxy.ReasonAuthOverHTTP {
			t.Errorf("plain with %q and %q: %d %q, want 403 credential-over-http", c[0], c[1], status, reason)
		}
	}

	if status, reason := proxy.ProbeBuildPlain(p, "", ""); status != 0 || reason != proxy.ReasonNone {
		t.Errorf("plain with no credential: %d %q, want it to pass", status, reason)
	}

	if status, reason := proxy.ProbeBuildInspect(p, "", ""); status != 0 || reason != proxy.ReasonNone {
		t.Errorf("inspect with no credential: %d %q, want it to pass", status, reason)
	}
}

// TestNewRefusesBadConfig checks the configuration errors.
func TestNewRefusesBadConfig(t *testing.T) {
	t.Parallel()

	bad := map[string]func(c *proxy.Config){
		"operation": func(c *proxy.Config) { c.Operation = "deploy" },
		"sink":      func(c *proxy.Config) { c.Records = nil },
		"nil sink":  func(c *proxy.Config) { c.Records = append(c.Records, nil) },
		"lifetime":  func(c *proxy.Config) { c.CALifetime = 0 },
	}

	for name, mut := range bad {
		cfg := baseConfig(newSink())
		mut(&cfg)

		if _, err := proxy.New(cfg); err == nil {
			t.Errorf("%s: New accepted the configuration", name)
		}
	}
}

// TestEndpointRefusesOtherListeners checks that an endpoint serves only on
// loopback and only for an endpoint rule.
func TestEndpointRefusesOtherListeners(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	l := listenLoopback(t)

	closeAfter(t, l)

	if err := e.p.ServeEndpoint(l, testHost, e.up.port); err == nil {
		t.Error("an inspect host was served as an endpoint")
	}

	ep := newEnv(t, withRules(endpointRules))

	var lc net.ListenConfig

	wild, err := lc.Listen(t.Context(), "tcp", ":0")
	if err != nil {
		t.Skip("no wildcard listener")
	}

	closeAfter(t, wild)

	if err := ep.p.ServeEndpoint(wild, testHost, ep.up.port); err == nil {
		t.Error("an endpoint was served on a listener beyond loopback")
	}
}

// parseCA decodes the CA certificate of a proxy.
func parseCA(t *testing.T, p *proxy.Proxy) *x509.Certificate {
	t.Helper()

	pemBytes := p.CACertificatePEM()
	if strings.Contains(string(pemBytes), "PRIVATE KEY") {
		t.Fatal("the exposed bytes hold a private key")
	}

	block, rest := pem.Decode(pemBytes)
	if block == nil || len(rest) != 0 || block.Type != "CERTIFICATE" {
		t.Fatal("the exposed bytes are not one certificate")
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}

	return cert
}

// TestCA checks the CA of the claim: ECDSA P-256, name constraints to the
// hosts of the inspect rules, no IP names, no sub-CA, the lifetime given, and
// no private key in the exposed bytes.
func TestCA(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	cfg := baseConfig(newSink())
	cfg.Rendered = render(t, `{"rules":[`+
		`{"id":"a","operations":["plan"],"host":"api.example.com","mode":"inspect","methods":["GET"],"paths":["/**"]},`+
		`{"id":"b","operations":["plan"],"host":"tunnel.example.com","mode":"tunnel"},`+
		`{"id":"c","operations":["apply"],"host":"apply.example.com","mode":"inspect","methods":["GET"],"paths":["/**"]}]}`)
	cfg.CALifetime = 90 * time.Minute
	cfg.Now = func() time.Time { return now }

	p, err := proxy.New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})

	cert := parseCA(t, p)

	if pub, ok := cert.PublicKey.(*ecdsa.PublicKey); !ok || pub.Curve != elliptic.P256() {
		t.Error("the CA key is not ECDSA P-256")
	}

	if !cert.IsCA || cert.MaxPathLen != 0 || !cert.MaxPathLenZero {
		t.Errorf("the CA must sign leaves only: %+v", cert)
	}

	if !slices.Equal(cert.PermittedDNSDomains, []string{"api.example.com"}) {
		t.Errorf("permitted names %v, want only the inspect host of this operation", cert.PermittedDNSDomains)
	}

	if len(cert.ExcludedIPRanges) != 2 {
		t.Errorf("excluded IP ranges %v, want all addresses", cert.ExcludedIPRanges)
	}

	if !cert.NotAfter.Equal(now.Add(90 * time.Minute)) {
		t.Errorf("NotAfter %v, want the lifetime of the claim", cert.NotAfter)
	}
}

// TestCAWithoutInspectHostIsConstrained checks that a CA with no inspect host
// still carries a name constraint.
func TestCAWithoutInspectHostIsConstrained(t *testing.T) {
	t.Parallel()

	p, err := proxy.New(baseConfig(newSink()))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})

	if len(parseCA(t, p).PermittedDNSDomains) == 0 {
		t.Error("a CA with no inspect host has no name constraint")
	}
}

// TestRecordBeforeDial checks that the start of an allowed request is with the
// sink before the job proxy connects to the host, and that its end follows when
// the connect fails.
//
// Guard under test: the call of start before the dial.
func TestRecordBeforeDial(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		rules  func(int) string
		method string
		starts int
	}{
		"tunnel": {tunnelRules, http.MethodConnect, 1},
		// The CONNECT of mode inspect has its own record.
		"inspect": {defaultRules, http.MethodGet, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var (
				e      *env
				before atomic.Bool
			)

			e = newEnv(t, withRules(tt.rules), func(o *options) {
				o.edit = func(cfg proxy.Config) proxy.Config {
					return proxy.WithPipeDial(cfg, func(context.Context) (net.Conn, error) {
						before.Store(poll(t, func() bool { return len(e.sink.allStarts()) == tt.starts }))

						return nil, proxy.ErrDialFailed
					})
				}
			})

			if tt.method == http.MethodConnect {
				if _, _, status := e.connectRaw(t, testHost+":"+portOf(e)); status != http.StatusBadGateway {
					t.Errorf("CONNECT = %d, want 502", status)
				}
			} else if rep := e.get(t, http1, "/v1/x"); rep.status != http.StatusBadGateway {
				t.Errorf("GET = %d, want 502", rep.status)
			}

			if !before.Load() {
				t.Error("the connect came before the start of the request was with the sink")
			}

			checkPair(t, e, tt.method)
		})
	}
}

// checkPair checks the start and the end of the request of the method.
func checkPair(t *testing.T, e *env, method string) {
	t.Helper()

	starts := e.sink.allStarts()
	start := starts[len(starts)-1]

	if start.Method != method || start.Host != testHost || start.RuleID == "" || start.ID < 1 ||
		!start.Allowed || start.Reason != proxy.ReasonNone || start.Status != 0 || start.Time.IsZero() {
		t.Errorf("start = %+v, want an allowed %s with its rule and no result", start, method)
	}

	end := endOf(t, e, start.ID)
	if end.Part != proxyrecord.PartEnd || !end.Allowed || end.Reason != proxy.ReasonDialFailed {
		t.Errorf("end = %+v, want the end of an allowed request with the reason dial-failed", end)
	}
}

// endOf waits for the part that ends the request id.
func endOf(t *testing.T, e *env, id int64) proxy.Record {
	t.Helper()

	var end proxy.Record

	if !poll(t, func() bool {
		recs := e.sink.all()
		for i := range recs {
			if recs[i].ID == id {
				end = recs[i]

				return true
			}
		}

		return false
	}) {
		t.Fatalf("no end for the request %d", id)
	}

	return end
}

// TestRefusedRequestHasOneRecord checks the parts and the IDs of refused
// requests, and that such a request keeps one place in the buffer.
//
// Guard under test: the free of the second slot in finish. Without it, the
// second request finds a full buffer.
func TestRefusedRequestHasOneRecord(t *testing.T) {
	t.Parallel()

	e := newEnv(t, withBuffer(3))
	e.sink.fail.Store(true)

	for range 2 {
		if status := plainStatus(t, e, fullRequest); status != http.StatusForbidden {
			t.Errorf("status %d, want 403", status)
		}
	}

	e.sink.fail.Store(false)

	for i, r := range e.sink.waitFor(t, 2) {
		if r.Part != proxyrecord.PartRefused || r.Allowed || r.ID != int64(i+1) {
			t.Errorf("record %d = %+v, want one refused part with the ID %d", i, r, i+1)
		}
	}

	if got := e.sink.allStarts(); len(got) != 0 {
		t.Errorf("starts = %+v, want none", got)
	}
}

// TestRequestNeedsTwoSlots checks that a request with room for only one record
// does not start: its end would have no place.
//
// Guard under test: slotsPerRequest in begin.
func TestRequestNeedsTwoSlots(t *testing.T) {
	t.Parallel()

	e := newEnv(t, withBuffer(1))

	if status := plainStatus(t, e, fullRequest); status != http.StatusServiceUnavailable {
		t.Errorf("status %d, want 503", status)
	}

	if got := e.up.requests(); len(got) != 0 {
		t.Errorf("the host got %d requests", len(got))
	}

	if err := e.p.Close(); !errors.Is(err, proxy.ErrRecordsLost) {
		t.Errorf("Close = %v, want %v", err, proxy.ErrRecordsLost)
	}
}

// serverHost makes the test host the server.
func serverHost(o *options) {
	o.edit = func(cfg proxy.Config) proxy.Config {
		cfg.Server = proxy.Server{Host: testHost, Port: cfg.Rendered.Rules()[0].Port}

		return cfg
	}
}

// TestServerDoesNotWait checks that records that wait do not hold back a CONNECT to the
// server.
func TestServerDoesNotWait(t *testing.T) {
	t.Parallel()

	e := newEnv(t, withRules(tunnelRules), serverHost)
	e.sink.fail.Store(true)

	if status := plainStatus(t, e, fullRequest); status != http.StatusForbidden {
		t.Fatalf("status %d, want 403", status)
	}

	if status := connectStatus(t, e); status != http.StatusOK {
		t.Errorf("CONNECT to the server = %d with records that wait, want 200", status)
	}

	e.sink.fail.Store(false)
	e.sink.waitFor(t, 1)
}

// TestServerConnectionHurriesTheRecords checks that a CONNECT to the server ends the
// wait of a record.
//
// Guard under test: hurry in connect.
func TestServerConnectionHurriesTheRecords(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const interval = time.Minute

		e := newPipeEnv(t, withRules(tunnelRules), func(o *options) {
			o.edit = func(cfg proxy.Config) proxy.Config {
				cfg.Server = proxy.Server{Host: testHost, Port: cfg.Rendered.Rules()[0].Port}
				cfg.RecordInterval = interval

				return cfg
			}
		})

		// The first batch does not wait. The record of the second connection waits for
		// the interval, or for the third connection.
		for n, want := range []int{1, 1, 2} {
			dialUnbound(t, e, e.up.pool)
			synctest.Wait()

			// The early batch can have the record of the third connection too.
			if got := len(e.sink.allStarts()); got != want && (n < 2 || got < want) {
				t.Errorf("%d starts with the sink after connection %d, want %d", got, n+1, want)
			}
		}
	})
}

// TestFinalErrorStopsEachRequest checks that after a final error of the sink the job
// proxy refuses each new request to a host. Only a tunnel to the server goes on, and not
// after the end of the phase.
//
// Guards under test: stopped in reserve, and passesWithNoRecord.
func TestFinalErrorStopsEachRequest(t *testing.T) {
	t.Parallel()

	for final, toServer := range map[error]int{
		proxy.ErrRecordsRefused: http.StatusOK, proxy.ErrRecordsEnded: http.StatusServiceUnavailable,
	} {
		e := newEnv(t, withRules(tunnelRules), serverHost)
		proxy.EndRecordsForTest(e.p, final)

		if status := plainStatus(t, e, fullRequest); status != http.StatusServiceUnavailable {
			t.Errorf("%v: a request to a host = %d, want 503", final, status)
		}

		if status := connectStatus(t, e); status != toServer {
			t.Errorf("%v: CONNECT to the server = %d, want %d", final, status, toServer)
		}

		wantLost := errors.Is(final, proxy.ErrRecordsRefused)
		if err := e.p.Close(); errors.Is(err, proxy.ErrRecordsLost) != wantLost {
			t.Errorf("%v: Close = %v, want lost %t", final, err, wantLost)
		}
	}
}

// serverPathRules names the test host on two ports and another host on the first port,
// all with tunnel rules, so that only the configured server host and port can use the
// exception.
func serverPathRules(port int) string {
	return fmt.Sprintf(`{"rules":[`+
		`{"id":"t","operations":["plan"],"host":%q,"port":%d,"mode":"tunnel"},`+
		`{"id":"t-next","operations":["plan"],"host":%q,"port":%d,"mode":"tunnel"},`+
		`{"id":"t-other","operations":["plan"],"host":"other.example","port":%d,"mode":"tunnel"}]}`,
		testHost, port, testHost, port+1, port)
}

// TestOnlyTheServerTargetPassesWithNoRecord checks the exact destination of the exception:
// only the configured server host and port go on when the records are full or a sink
// refused them. Another port of the server and another host get 503. TLS through the
// server tunnel is the TLS of the server, with its own certificate verification. Each
// omission counts as a missing request in Close.
//
// Guards under test: peerOf, passesWithNoRecord, and the missing count in close.
func TestOnlyTheServerTargetPassesWithNoRecord(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		buffer int
		final  error
	}{
		"full buffer":     {1, nil},
		"refused records": {0, proxy.ErrRecordsRefused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, withRules(serverPathRules), serverHost, withBuffer(tt.buffer))

			if tt.final != nil {
				proxy.EndRecordsForTest(e.p, tt.final)
			}

			checkServerTunnelTLS(t, e)
			checkServerDeniedTargets(t, e)
			checkServerTunnelClose(t, e)
		})
	}
}

// checkServerTunnelTLS checks that the tunnel to the server opens and carries the TLS of
// the server, verified with the server roots.
func checkServerTunnelTLS(t *testing.T, e *env) {
	t.Helper()

	c, _, status := e.connectRaw(t, testHost+":"+portOf(e))
	if status != http.StatusOK {
		t.Errorf("CONNECT to the server = %d, want 200", status)

		return
	}

	tc := tls.Client(c, &tls.Config{
		ServerName: testHost, RootCAs: e.up.pool, MinVersion: tls.VersionTLS12,
	})
	if err := tc.HandshakeContext(t.Context()); err != nil {
		t.Errorf("TLS through the server tunnel: %v", err)
	}

	if err := tc.Close(); err != nil {
		t.Errorf("close the server tunnel: %v", err)
	}
}

// checkServerDeniedTargets checks that another port of the server and another host get
// 503.
func checkServerDeniedTargets(t *testing.T, e *env) {
	t.Helper()

	for _, target := range []string{
		testHost + ":" + strconv.Itoa(e.up.port+1),
		"other.example:" + portOf(e),
	} {
		if _, _, status := e.connectRaw(t, target); status != http.StatusServiceUnavailable {
			t.Errorf("CONNECT %s = %d, want 503", target, status)
		}
	}
}

// checkServerTunnelClose checks that Close counts each omission of the three requests.
func checkServerTunnelClose(t *testing.T, e *env) {
	t.Helper()

	err := e.p.Close()
	if err == nil {
		t.Fatal("Close = nil, want an error")
		return
	}

	text := err.Error()
	if !errors.Is(err, proxy.ErrRecordsLost) || !strings.Contains(text, "confirm: 3") {
		t.Errorf("Close = %v, want %v with the count 3", err, proxy.ErrRecordsLost)
	}
}

// TestServerSlots checks that tunnels to a host of the rules cannot take the slots of
// the server, that the server has a limit of its own, and that another port of the
// server is a host of the rules.
//
// Guards under test: slots, and the port in peerOf.
func TestServerSlots(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		offset, hosts, servers, want int
	}{
		"no slot for hosts":         {0, 0, 1, http.StatusOK},
		"no slot for the server":    {0, 1, 0, http.StatusServiceUnavailable},
		"another port, no slot":     {1, 0, 1, http.StatusServiceUnavailable},
		"another port, with a slot": {1, 1, 0, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, withRules(tunnelRules), func(o *options) {
				o.edit = func(cfg proxy.Config) proxy.Config {
					cfg.Server = proxy.Server{Host: testHost, Port: cfg.Rendered.Rules()[0].Port + tt.offset}

					return cfg
				}
			})
			proxy.TakeSlotsForTest(e.p, tt.hosts, tt.servers)

			if status := connectStatus(t, e); status != tt.want {
				t.Errorf("CONNECT = %d, want %d", status, tt.want)
			}
		})
	}
}

// TestLongMethodIsNotKept checks that a record in the buffer does not hold a value that
// a record must not have.
//
// Guard under test: cleanRecord in finish.
func TestLongMethodIsNotKept(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	method := strings.Repeat("M", 20<<10)
	c := dialRaw(t, e.addr)
	send(t, c, method+" "+fullRequest+" HTTP/1.1\r\nHost: x.example\r\n\r\n")

	if rep, _ := readReply(bufio.NewReader(c)); rep.status != http.StatusForbidden {
		t.Errorf("status %d, want 403", rep.status)
	}

	if got := e.sink.waitFor(t, 1)[0]; got.Method != "" {
		t.Errorf("the record has a method of %d bytes, want none", len(got.Method))
	}
}

// TestFinalErrorAfterTheReserve checks that a request does not reach the host when
// the sink gives its final error between the reserve and the start.
//
// Guards under test: the result of start in tunnel, in inspect and in exchange.
func TestFinalErrorAfterTheReserve(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		rules func(int) string
		// calls is the number of the time that comes with the final error.
		calls int32
		ask   func(t *testing.T, e *env) int
	}{
		"tunnel":  {tunnelRules, 1, connectStatus},
		"inspect": {defaultRules, 1, connectStatus},
		// The second time is that of the certificate for the host.
		"a request in inspect": {defaultRules, 3, func(t *testing.T, e *env) int {
			t.Helper()

			return e.get(t, http1, "/v1/x").status
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var dials atomic.Int32

				e := endingEnv(t, tt.rules, tt.calls, &dials)

				if status := tt.ask(t, e); status != http.StatusServiceUnavailable {
					t.Errorf("status = %d, want 503", status)
				}

				if n := dials.Load(); n != 0 {
					t.Errorf("%d connections to the host, want none", n)
				}

				// The refusal has no record on a sink that ended, so Close reports it.
				if err := e.p.Close(); !errors.Is(err, proxy.ErrRecordsLost) {
					t.Errorf("Close = %v, want %v", err, proxy.ErrRecordsLost)
				}
			})
		})
	}
}

// endingEnv starts a job proxy whose sinks give their final error when the job proxy
// reads the time for the call number calls. The time of a start is read just before
// the start is queued. Call it only inside synctest.Test. It counts the connections to the host in dials.
func endingEnv(t *testing.T, rules func(int) string, calls int32, dials *atomic.Int32) *env {
	t.Helper()

	var (
		p     atomic.Pointer[proxy.Proxy]
		count atomic.Int32
	)

	e := newPipeEnv(t, withRules(rules), func(o *options) {
		o.edit = func(cfg proxy.Config) proxy.Config {
			cfg.Now = func() time.Time {
				if running := p.Load(); running != nil && count.Add(1) == calls {
					proxy.EndRecordsForTest(running, proxy.ErrRecordsEnded)
				}

				// The clock of a test bubble starts at this time.
				return time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)
			}

			return proxy.WithPipeDial(cfg, func(context.Context) (net.Conn, error) {
				dials.Add(1)

				return nil, proxy.ErrDialFailed
			})
		}
	})
	p.Store(e.p)

	return e
}

func connectStatus(t *testing.T, e *env) int {
	t.Helper()

	_, _, status := e.connectRaw(t, testHost+":"+portOf(e))

	return status
}

// TestCloseWaitsForTheRequests checks that Close ends a request that waits for its
// host, that it keeps the record of that request, and that a later request gets
// 503 and reaches no host.
//
// Guards under test: enter, and cancel and the wait in Close.
func TestCloseWaitsForTheRequests(t *testing.T) {
	t.Parallel()

	dialing := make(chan struct{}, 2)
	e := newEnv(t, func(o *options) {
		o.edit = func(cfg proxy.Config) proxy.Config {
			return proxy.WithPipeDial(cfg, func(ctx context.Context) (net.Conn, error) {
				dialing <- struct{}{}
				<-ctx.Done()
				// Close comes before the end of the request without its wait.
				pause(t, 50*time.Millisecond)

				return nil, fmt.Errorf("dial: %w", ctx.Err())
			})
		}
	})

	target := testHost + ":" + portOf(e)
	w := httptest.NewRecorder()
	served := make(chan struct{})

	r := httptest.NewRequestWithContext(t.Context(), http.MethodConnect, target, http.NoBody)
	r.RequestURI, r.Host = target, target

	// The server does not see that the client is gone before it read the body, so only
	// Close can end this request.
	c, _ := e.rawTLS(t)
	send(t, c, "GET /v1/x HTTP/1.1\r\n"+hostHeader(e)+"Content-Length: 5\r\n\r\n")
	<-dialing

	if err := e.p.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}

	if got := e.sink.requestRecords(); len(got) != 1 || got[0].Part != proxyrecord.PartEnd {
		t.Errorf("records after Close = %+v, want the end of the request", got)
	}

	go func() {
		defer close(served)

		e.p.ServeHTTP(w, r)
	}()
	<-served

	if w.Code != http.StatusServiceUnavailable || len(dialing) != 0 {
		t.Errorf("a request after Close = %d with %d connections, want 503 and none", w.Code, len(dialing))
	}
}

// TestServerSlotLimit checks that the limit of connections to the server holds, and
// that a connection that ended gives its slot back.
//
// Guards under test: MaxServerConnections in New, and release.
func TestServerSlotLimit(t *testing.T) {
	t.Parallel()

	limits := noLimits()
	limits.MaxServerConnections = 1

	e := newEnv(t, withRules(tunnelRules), withLimits(limits), withConfig(func(cfg proxy.Config) proxy.Config {
		cfg.Server = proxy.Server{Host: testHost, Port: cfg.Rendered.Rules()[0].Port}

		return cfg
	}))

	first, _, status := e.connectRaw(t, testHost+":"+portOf(e))
	if status != http.StatusOK {
		t.Fatalf("the first CONNECT = %d, want 200", status)
	}

	if status = connectStatus(t, e); status != http.StatusServiceUnavailable {
		t.Errorf("a CONNECT over the limit = %d, want 503", status)
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	if !poll(t, func() bool { return connectStatus(t, e) == http.StatusOK }) {
		t.Error("the connection that ended keeps its slot")
	}
}

// TestInspectNeedsASlot checks that a connection of mode inspect counts too.
//
// Guard under test: acquire in inspect.
func TestInspectNeedsASlot(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	proxy.TakeSlotsForTest(e.p, 0, 1)

	if status := connectStatus(t, e); status != http.StatusServiceUnavailable {
		t.Errorf("CONNECT with no slot = %d, want 503", status)
	}
}

// plainRules is one rule for plain requests to the test host, with no credential.
func plainRules(port int) string {
	return fmt.Sprintf(`{"rules":[{"id":"p","operations":["plan"],"host":%q,"port":%d,`+
		`"mode":"inspect","methods":["GET"],"paths":["/v1/**"]}]}`, testHost, port)
}

// TestPlainRequestNeedsASlot checks that a request outside of a tunnel counts too, that it
// gives its slot back, and that a request in an inspected tunnel needs no second slot.
//
// Guards under test: acquire, release and the kind of the target in exchange.
func TestPlainRequestNeedsASlot(t *testing.T) {
	t.Parallel()

	limits := noLimits()
	limits.MaxConnections = 1

	e := newEnv(t, withRules(plainRules), withLimits(limits))
	target := "http://" + testHost + ":" + portOf(e) + "/v1/x"

	// The host speaks TLS, so its answer to a plain request does not matter here.
	for range 2 {
		if status := plainStatus(t, e, target); status == http.StatusServiceUnavailable || status == 0 {
			t.Errorf("a plain request with a free slot = %d, want the answer of the host", status)
		}
	}

	c, br := e.rawTLS(t)

	if status := plainStatus(t, e, target); status != http.StatusServiceUnavailable {
		t.Errorf("a plain request with no slot = %d, want 503", status)
	}

	if rep := rawRequest(t, c, br, "GET /v1/x HTTP/1.1\r\n"+hostHeader(e)+"\r\n"); rep.status != http.StatusOK {
		t.Errorf("a request in the tunnel = %d, want 200", rep.status)
	}
}
