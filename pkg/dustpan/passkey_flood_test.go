package dustpan_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const (
	// slowConnections and slowRead make a slow database: a few connections, each of
	// which is busy for the time of one call.
	slowConnections = 4
	slowRead        = 20 * time.Millisecond
	// floodBrowsers is the count of the clients of a flood with unknown passkeys.
	// They fill the bound of the ends of one address.
	floodBrowsers = mfasvc.WaitingPerAddress + 200
	// stolenBrowsers is the count of the clients of a flood with the credential ID
	// of a break-glass account.
	stolenBrowsers = 300
	// glassLimit is the most time of the slow database that passes before the end of a
	// break-glass sign-in during a flood.
	glassLimit = 3 * time.Second
	// floodGlassID and otherGlassID are the two break-glass accounts.
	floodGlassID = "prn-glass"
	otherGlassID = "prn-glass-other"
	// floodAddress is the address of a flood. quietAddress sends only a sign-in.
	floodAddress = "192.0.2.1"
	quietAddress = "192.0.2.77"
)

// slowClock counts the calls of a slow database. The count is the clock of the
// flood test: a busy machine makes the flood and the database slower together, so
// the clock does not run ahead of the server as the time of the machine does.
type slowClock struct {
	calls       atomic.Int64
	connections int32
}

// delay holds one call for slowRead.
func (c *slowClock) delay() {
	<-time.NewTimer(slowRead).C
	c.calls.Add(1)
}

// passed returns the time in which the connections of the pool make the calls that
// came after the count since.
func (c *slowClock) passed(since int64) time.Duration {
	return time.Duration(c.calls.Load()-since) * slowRead / time.Duration(c.connections)
}

// slowCalls delays each call of a store as a slow database does.
type slowCalls struct {
	clock       *slowClock
	connections chan struct{}
}

func newSlowCalls(clock *slowClock) slowCalls {
	return slowCalls{clock: clock, connections: make(chan struct{}, slowConnections)}
}

func (s slowCalls) wait() {
	s.connections <- struct{}{}

	s.clock.delay()
	<-s.connections
}

// slowSQLite is slow at each call that the end of a passkey sign-in makes before
// the server knows its caller.
type slowSQLite struct {
	*sqlite.Store

	slow slowCalls
}

func (s slowSQLite) PasskeyByCredentialID(ctx context.Context, id []byte) (mfa.Passkey, error) {
	s.slow.wait()

	return s.Store.PasskeyByCredentialID(ctx, id)
}

func (s slowSQLite) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	s.slow.wait()

	return s.Store.GetPrincipal(ctx, id)
}

func (s slowSQLite) AddNameFailure(ctx context.Context, f authgate.NameFailure) (authgate.NameLock, error) {
	s.slow.wait()

	return s.Store.AddNameFailure(ctx, f)
}

// slowSettings is a setting.Store with a slow read.
type slowSettings struct {
	setting.Store

	slow slowCalls
}

func (s slowSettings) Load(ctx context.Context, scope setting.Scope) (setting.Stored, error) {
	s.slow.wait()

	stored, err := s.Store.Load(ctx, scope)
	if err != nil {
		return stored, fmt.Errorf("slow read: %w", err)
	}

	return stored, nil
}

// slowProxyURL returns the URL of the PostgreSQL database at raw behind a proxy
// that delays each message to the database, so each query is slow. The proxy ends
// with the test.
func slowProxyURL(t *testing.T, raw string, clock *slowClock) string {
	t.Helper()

	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		t.Skip("the PostgreSQL case needs a URL with a host")
	}

	target := u.Host
	if u.Port() == "" {
		target = net.JoinHostPort(u.Hostname(), "5432")
	}

	ln := openTestListener(t)

	var conns sync.WaitGroup

	conns.Go(func() {
		for {
			client, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}

			conns.Go(func() { forwardSlowly(client, target, clock) })
		}
	})

	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil {
			t.Errorf("close the proxy: %v", closeErr)
		}

		conns.Wait()
	})

	u.Host = ln.Addr().String()

	return u.String()
}

// forwardSlowly connects client to the address target. It delays each message of
// the client. It returns when one side closes.
func forwardSlowly(client net.Conn, target string, clock *slowClock) {
	defer closeQuietly(client)

	var dialer net.Dialer

	server, err := dialer.DialContext(context.Background(), "tcp", target)
	if err != nil {
		return
	}

	var back sync.WaitGroup

	back.Go(func() {
		defer closeQuietly(client)

		if _, copyErr := io.Copy(client, server); copyErr != nil {
			return
		}
	})

	buf := make([]byte, 1<<16)

	for {
		n, readErr := client.Read(buf)
		if n > 0 {
			clock.delay()

			if _, err = server.Write(buf[:n]); err != nil {
				break
			}
		}

		if readErr != nil {
			break
		}
	}

	closeQuietly(server)
	back.Wait()
}

// closeQuietly closes c. The other side can have closed it before.
func closeQuietly(c io.Closer) {
	if err := c.Close(); err != nil {
		return
	}
}

// stackStores is the part of a store that holds the stacks.
type stackStores interface {
	stack.Store
	stack.UpdateStore
	stack.CheckpointStore
	stack.EventStore
}

// floodStore is a store that a server can use for everything.
type floodStore interface {
	stackStores
	namespace.Store
	secret.KeyStore
	workspace.Store
	workspace.StateStore
	inventory.Reader
	passkeyRows
}

// passkeyRows is the part of a store that the test seeds.
type passkeyRows interface {
	mfa.PasskeyStore
	mfasvc.UsedResponses
	mfasvc.PrincipalRecords
	mfasvc.Auditor
	CreatePrincipal(ctx context.Context, p principal.Principal, e audit.Entry) error
}

// seedFloodGlass stores the break-glass account id with a passkey.
func seedFloodGlass(
	t *testing.T, rows passkeyRows, auth *webauthntest.Authenticator, id string,
) *webauthntest.Credential {
	t.Helper()

	rp, err := gowebauthn.New(localPublicURL)
	if err != nil {
		t.Fatalf("relying party: %v", err)
	}

	svc, err := mfasvc.New(mfasvc.Config{
		Store: rows, Used: rows, Principals: rows, Lanes: nil, RP: rp, Audit: rows, Now: nil, Log: nil,
		Authorizer: nil, Reach: nil, FreshWindow: nil,
	})
	if err != nil {
		t.Fatalf("passkey service: %v", err)
	}

	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	var entry audit.Entry

	entry.At, entry.Namespace, entry.Subject, entry.Action = at, audit.ServerScope, "test", "server:manage-principals"
	entry.Object, entry.Channel, entry.Kind = principal.Ref(id), audit.ChannelAPI, audit.KindChange
	entry.Outcome, entry.SourceIP, entry.UserAgent = audit.OutcomeSuccess, "192.0.2.1", "test"

	err = rows.CreatePrincipal(t.Context(), principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: "break-glass:" + id,
		DisplayName: id, Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
		BreakGlass: true,
	}, entry)
	if err != nil {
		t.Fatalf("create the break-glass account: %v", err)
	}

	cred, err := webauthntest.NewCredential([]byte(id), false)
	if err != nil {
		t.Fatalf("credential: %v", err)
	}

	entry.Action, entry.Subject = "caller:manage-sign-in", id
	actor := mfasvc.Actor{
		Entry:       entry,
		PrincipalID: id,
		SessionID:   "ses-glass",
		Caller:      nil,
		SignedInAt:  time.Time{},
		Fresh:       true,
		Generation:  1,
	}
	person := mfa.Person{ID: id, Name: id, DisplayName: id}

	options, err := svc.BeginRegistration(t.Context(), actor, person)
	if err != nil {
		t.Fatalf("begin the registration: %v", err)
	}

	challenge, err := webauthntest.ChallengeOf(options)
	if err != nil {
		t.Fatalf("challenge: %v", err)
	}

	response, err := auth.Register(cred, webauthntest.For(challenge))
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	_, _, err = svc.FinishRegistration(
		t.Context(),
		actor,
		person,
		mfasvc.NewPasskey{Name: "key", EnrollmentCode: "", Response: response},
	)
	if err != nil {
		t.Fatalf("finish the registration: %v", err)
	}

	return cred
}

// floodClient sends the requests of a passkey sign-in over HTTP.
type floodClient struct {
	http    *http.Client
	auth    *webauthntest.Authenticator
	url     string
	address string
}

// floodAnswer is the answer to a request. cookie is its challenge cookie, or nil.
type floodAnswer struct {
	cookie *http.Cookie
	body   []byte
	status int
}

// post sends body to path with the cookie.
func (c *floodClient) post(ctx context.Context, path, body string, cookie *http.Cookie) (floodAnswer, error) {
	var none floodAnswer

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+path, strings.NewReader(body))
	if err != nil {
		return none, fmt.Errorf("make the request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Forwarded-For", c.address)

	if cookie != nil {
		req.AddCookie(cookie)
	}

	res, err := c.http.Do(req)
	if err != nil {
		return none, fmt.Errorf("send the request: %w", err)
	}

	raw, err := io.ReadAll(res.Body)
	if err = errors.Join(err, res.Body.Close()); err != nil {
		return none, fmt.Errorf("read the answer: %w", err)
	}

	out := floodAnswer{cookie: nil, body: raw, status: res.StatusCode}

	for _, got := range res.Cookies() {
		if got.Name == signinchallenge.Cookie {
			out.cookie = got
		}
	}

	return out, nil
}

// errNoFloodStart reports a start with no challenge.
var errNoFloodStart = errors.New("the start gave no challenge")

// ceremony is a started sign-in with the body of its end.
type ceremony struct {
	cookie *http.Cookie
	body   string
}

// start starts a sign-in and makes the body of its end with cred.
func (c *floodClient) start(ctx context.Context, cred *webauthntest.Credential) (ceremony, error) {
	var none ceremony

	got, err := c.post(ctx, webauthnBeginRoute, "", nil)
	if err != nil {
		return none, err
	}

	if got.status != http.StatusOK || got.cookie == nil {
		return none, fmt.Errorf("%w: status %d: %s", errNoFloodStart, got.status, got.body)
	}

	challenge, err := webauthntest.ChallengeOf(got.body)
	if err != nil {
		return none, fmt.Errorf("challenge: %w", err)
	}

	response, err := c.auth.Assert(cred, webauthntest.For(challenge))
	if err != nil {
		return none, fmt.Errorf("assert: %w", err)
	}

	body, err := json.Marshal(map[string]any{"response": json.RawMessage(response), "reason": "the flood test"})
	if err != nil {
		return none, fmt.Errorf("encode: %w", err)
	}

	return ceremony{cookie: got.cookie, body: string(body)}, nil
}

// refusedWith runs a sign-in with cred. It reports whether its end got the answer
// status.
func (c *floodClient) refusedWith(ctx context.Context, cred *webauthntest.Credential, status int) bool {
	in, err := c.start(ctx, cred)
	if err != nil {
		return false
	}

	got, err := c.post(ctx, webauthnFinishRoute, in.body, in.cookie)

	return err == nil && got.status == status &&
		(status != http.StatusServiceUnavailable || strings.Contains(string(got.body), errcode.MFASignInBusy))
}

// from returns the client with the client address address.
func (c *floodClient) from(address string) *floodClient {
	return &floodClient{http: c.http, auth: c.auth, url: c.url, address: address}
}

// TestKnownBreakGlassPassesAFloodOnASlowDatabase floods the end of the passkey
// sign-in over HTTP, on a slow database of each kind. The first flood has unknown
// passkeys, comes from the address of the break-glass account, and has more ends
// than one address can have. The second one has the credential ID of one
// break-glass account, and another break-glass account signs in. Each
// break-glass sign-in passes in less than 3 seconds of the slow database.
func TestKnownBreakGlassPassesAFloodOnASlowDatabase(t *testing.T) {
	t.Parallel()

	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()

		st := openFloodSQLite(t)
		clock := &slowClock{calls: atomic.Int64{}, connections: slowConnections}
		slow := newSlowCalls(clock)

		runGlassFloods(t, clock, slowSQLite{Store: st, slow: slow}, slowSettings{Store: st.SettingStore(), slow: slow})
	})

	t.Run("postgres", func(t *testing.T) {
		t.Parallel()

		base := os.Getenv(postgresURLEnv)
		if base == "" {
			t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL case")
		}

		// pgx defaults to the larger of four and the CPU count. A ten-connection
		// pool can make ten calls during one delay. Exercise the
		// four-connection bottleneck too when the default pool is larger.
		cfg, err := pgxpool.ParseConfig(base)
		if err != nil {
			t.Fatal("cannot read the PostgreSQL pool size")
		}
		t.Run("default", func(t *testing.T) {
			t.Parallel()

			runPostgresFlood(t, base, cfg.MaxConns, "")
		})
		if cfg.MaxConns > slowConnections {
			t.Run("four", func(t *testing.T) {
				t.Parallel()

				runPostgresFlood(t, base, slowConnections, fmt.Sprintf("&pool_max_conns=%d", slowConnections))
			})
		}
	})
}

func runPostgresFlood(t *testing.T, base string, connections int32, options string) {
	t.Helper()

	clock := &slowClock{calls: atomic.Int64{}, connections: connections}
	raw := slowProxyURL(t, isolatedPostgresURL(t, base), clock)
	st, err := postgres.Open(t.Context(), raw+options)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)

	runGlassFloods(t, clock, st, st.SettingStore())
}

// runGlassFloods runs the two floods on a server with the store st.
func runGlassFloods(t *testing.T, clock *slowClock, st floodStore, settings setting.Store) {
	t.Helper()

	auth := webauthntest.New("dustpan.example", localPublicURL)
	glass, other := seedFloodGlass(t, st, auth, floodGlassID), seedFloodGlass(t, st, auth, otherGlassID)
	client, _ := serveFlood(t, st, settings, auth)

	stop := startFlood(t, client, floodBrowsers, nil, http.StatusServiceUnavailable)
	client.signInFast(t, clock, "flood with unknown passkeys", glass)
	stop()

	stop = startFlood(t, client, stolenBrowsers, glass.ID, http.StatusUnauthorized)
	client.from(quietAddress).signInFast(t, clock, "flood with a stolen credential ID", other)
	stop()
}

// serveFlood runs a server with the store st. It returns a client at floodAddress,
// and a function that stops the server. The server also stops with the test.
func serveFlood(
	t *testing.T, st floodStore, settings setting.Store, auth *webauthntest.Authenticator,
) (*floodClient, func()) {
	t.Helper()

	ln := openTestListener(t)
	srv := newFloodServer(t, st, settings, dustpan.WithListener(ln))

	ctx, cancel := context.WithCancel(t.Context())
	done := runServer(ctx, srv)

	stop := sync.OnceFunc(func() {
		cancel()

		if runErr := <-done; runErr != nil {
			t.Errorf("run: %v", runErr)
		}
	})
	t.Cleanup(stop)

	return newFloodClient(t, auth, "http://"+ln.Addr().String()), stop
}

// newFloodServer returns a server with the store st that trusts a proxy on the
// loopback addresses.
func newFloodServer(t *testing.T, st floodStore, settings setting.Store, more ...dustpan.Option) *dustpan.Server {
	t.Helper()

	opts := append(builtinServerOptions(t),
		dustpan.WithNamespaceStore(st), dustpan.WithStackStore(st), dustpan.WithUpdateStore(st),
		dustpan.WithCheckpointStore(st), dustpan.WithEventStore(st), dustpan.WithSecretKeyStore(st),
		dustpan.WithWorkspaceStore(st), dustpan.WithStateStore(st), dustpan.WithInventoryReader(st),
		dustpan.WithSettings(settings, session.SettingDeclarations(), nil),
		dustpan.WithTrustedProxies(netip.MustParsePrefix("127.0.0.0/8")),
		dustpan.WithPublicURL(localPublicURL),
	)

	srv, err := dustpan.NewServer(append(opts, more...)...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	return srv
}

// newFloodClient returns a client of the server at base, at floodAddress.
func newFloodClient(t *testing.T, auth *webauthntest.Authenticator, base string) *floodClient {
	t.Helper()

	transport := &http.Transport{MaxIdleConnsPerHost: floodBrowsers}
	t.Cleanup(transport.CloseIdleConnections)

	return &floodClient{
		http: &http.Client{Transport: transport, CheckRedirect: nil, Jar: nil, Timeout: 0},
		auth: auth, url: base, address: floodAddress,
	}
}

// TestServerCountsTheFailuresOfABreakGlassAccount sends the failures of one alert
// to a running server. The server stores the alert while it runs, and also when it
// stops before the time of the count or gets the failures during its drain.
func TestServerCountsTheFailuresOfABreakGlassAccount(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		serve serveFunc
		name  string
		early bool
	}{
		{name: "running server", serve: serveFlood, early: false},
		{name: "stopped server", serve: serveFlood, early: true},
		{name: "server that drains", serve: serveDraining, early: true},
		{name: "own HTTP server", serve: serveOwn, early: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			st := openFloodSQLite(t)
			stop := failAsGlass(t, st, tc.serve)

			if tc.early {
				stop()

				if !hasFailureAlert(t, st) {
					t.Fatal("the stopped server stored no alert for the failures")
				}

				return
			}

			// With no alert, the time limit of the test run ends this wait.
			for !hasFailureAlert(t, st) {
				<-time.NewTimer(100 * time.Millisecond).C
			}
		})
	}
}

// openFloodSQLite opens a new SQLite store for the test.
func openFloodSQLite(t *testing.T) *sqlite.Store {
	t.Helper()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close the store: %v", closeErr)
		}
	})

	return st
}

// serveOwn serves the handler of a server with the store st from an HTTP server of
// the test, as a program that embeds OpenDustpan does.
func serveOwn(
	t *testing.T, st floodStore, settings setting.Store, auth *webauthntest.Authenticator,
) (*floodClient, func()) {
	t.Helper()

	srv := newFloodServer(t, st, settings)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("start: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	own := httptest.NewServer(srv.Handler())

	var watch sync.WaitGroup

	watch.Go(func() { srv.WatchSignIns(ctx) })

	stop := sync.OnceFunc(func() {
		own.Close()
		cancel()
		watch.Wait()
	})
	t.Cleanup(stop)

	return newFloodClient(t, auth, own.URL), stop
}

// drainLog holds the server after it marks readiness unavailable and before
// it closes the listener. Only the goroutine announcing the drain waits.
type drainLog struct {
	started chan struct{}
	resume  chan struct{}
}

func (l *drainLog) Enabled(_ context.Context, level slog.Level) bool { return level == slog.LevelInfo }
func (l *drainLog) WithAttrs([]slog.Attr) slog.Handler               { return l }
func (l *drainLog) WithGroup(string) slog.Handler                    { return l }

func (l *drainLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "draining: readiness answers 503" {
		close(l.started)
		<-l.resume
	}

	return nil
}

// serveDraining starts the real drain and keeps it open until the test
// has received all the sign-in answers, regardless of the database speed.
func serveDraining(
	t *testing.T, st floodStore, settings setting.Store, auth *webauthntest.Authenticator,
) (*floodClient, func()) {
	t.Helper()

	ln := openTestListener(t)
	drain := &drainLog{
		started: make(chan struct{}), resume: make(chan struct{}),
	}
	srv := newFloodServer(t, st, settings, dustpan.WithListener(ln), dustpan.WithLogger(slog.New(drain)))

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Run(ctx); err != nil {
			t.Errorf("run: %v", err)
		}
	}()

	stop := sync.OnceFunc(func() {
		cancel()
		close(drain.resume)
		<-done
	})
	t.Cleanup(stop)

	client := newFloodClient(t, auth, "http://"+ln.Addr().String())

	// The answer shows that the server runs, so the signal starts the drain.
	if got, err := client.post(t.Context(), webauthnBeginRoute, "", nil); err != nil || got.status != http.StatusOK {
		t.Fatalf("first start: status %d, %v", got.status, err)
	}

	cancel()
	select {
	case <-drain.started:
	case <-done:
		t.Fatal("the server stopped before it announced the drain")
	}
	if !srv.Draining() {
		t.Fatal("the server still accepts new work")
	}

	return client, stop
}

// serveFunc runs a server. It returns a client and a function that stops the
// server.
type serveFunc func(
	t *testing.T, st floodStore, settings setting.Store, auth *webauthntest.Authenticator,
) (*floodClient, func())

// failAsGlass runs a server with the store st and sends the failures of one alert
// for floodGlassID. It returns a function that stops the server.
func failAsGlass(t *testing.T, st *sqlite.Store, serve serveFunc) func() {
	t.Helper()

	auth := webauthntest.New("dustpan.example", localPublicURL)
	glass := seedFloodGlass(t, st, auth, floodGlassID)
	client, stop := serve(t, st, st.SettingStore(), auth)

	stolen, err := webauthntest.NewCredential([]byte(floodGlassID), false)
	if err != nil {
		t.Fatalf("credential: %v", err)
	}

	stolen.ID = glass.ID

	for i := range authgate.BreakGlassAlertLimit {
		in, startErr := client.start(t.Context(), stolen)
		if startErr != nil {
			t.Fatalf("start sign-in %d: %v", i+1, startErr)
		}

		got, endErr := client.post(t.Context(), webauthnFinishRoute, in.body, in.cookie)
		if endErr != nil || got.status != http.StatusUnauthorized {
			t.Fatalf("finish sign-in %d: status %d, %v, want 401", i+1, got.status, endErr)
		}
	}

	return stop
}

// hasFailureAlert reports whether st has the alert for the failures of floodGlassID.
func hasFailureAlert(t *testing.T, st *sqlite.Store) bool {
	t.Helper()

	got, err := st.Notifications().After(t.Context(), notify.ServerScope(), 0, 100)
	if err != nil {
		t.Fatalf("read the alerts: %v", err)
	}

	return slices.ContainsFunc(got, func(n notify.Notification) bool {
		return n.Type == notify.SignInLocked && strings.Contains(n.Summary, floodGlassID)
	})
}

// signInFast signs in five times with the break-glass passkey cred. Each end
// passes before clock moves on by glassLimit.
func (c *floodClient) signInFast(t *testing.T, clock *slowClock, when string, cred *webauthntest.Credential) {
	t.Helper()

	for n := range 5 {
		in, err := c.start(t.Context(), cred)
		if err != nil {
			t.Fatalf("%s: break-glass start %d: %v", when, n+1, err)
		}

		begin := clock.calls.Load()

		got, err := c.post(t.Context(), webauthnFinishRoute, in.body, in.cookie)
		if took := clock.passed(begin); err != nil || got.status >= http.StatusBadRequest || took >= glassLimit {
			t.Errorf(
				"%s: break-glass sign-in %d: status %d after %s (%v): %s",
				when,
				n+1,
				got.status,
				took,
				err,
				got.body,
			)
		} else {
			t.Logf(
				"%s: break-glass sign-in %d: status %d after %s",
				when,
				n+1,
				got.status,
				took.Round(time.Millisecond),
			)
		}
	}
}

// startFlood sends bad ends from browsers clients until the caller calls stop or
// the test ends. Each one has the credential ID id, or its own unknown one when id
// is nil. It returns when the first end got the answer status.
func startFlood(t *testing.T, client *floodClient, browsers int, id []byte, status int) func() {
	t.Helper()

	var (
		flood sync.WaitGroup
		once  sync.Once
	)

	full := make(chan struct{})

	ctx, cancel := context.WithCancel(t.Context())
	stop := func() {
		cancel()
		flood.Wait()
	}

	t.Cleanup(stop)

	for range browsers {
		// A credential counts its uses, so two clients cannot share one.
		stranger, err := webauthntest.NewCredential([]byte(floodGlassID), false)
		if err != nil {
			t.Fatalf("credential: %v", err)
		}

		if id != nil {
			stranger.ID = id
		}

		flood.Go(func() {
			for ctx.Err() == nil {
				if client.refusedWith(ctx, stranger, status) {
					once.Do(func() { close(full) })
				}
			}
		})
	}

	// With no such answer, the time limit of the test run ends this wait.
	<-full

	return stop
}
