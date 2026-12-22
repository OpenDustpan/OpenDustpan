package notifications_test

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc/apidesctest"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	apinotifications "opendustpan.org/opendustpan/internal/api/notifications"
	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/authgate/authgatetest"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/subscriptionsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/sinks"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// packageSources holds every Go file in this package, so TestNoMuxBypass can
// prove that no production file reaches the mux without recording.
//
//go:embed *.go
var packageSources embed.FS

const (
	read   = identity.ActionNamespaceRead
	manage = identity.ActionNamespaceManageNotifications

	// canary stands for the token in a webhook URL. It must never appear in an
	// answer, an audit entry or a log line.
	canary = "CANARY-9f3a2c"

	// webhookURL is the URL of a webhook sink. Its path and query are secret: no
	// answer, audit entry or log line may show them.
	webhookURL  = "https://hooks.example.com/ops/" + canary + "?token=" + canary
	webhookHost = "hooks.example.com"

	base              = "/api/dustpan/v1/namespaces/acme/sinks"
	subscriptionsBase = "/api/dustpan/v1/namespaces/acme/subscriptions"
)

// grantsOf returns the actions of a subject. The token of a subject is its
// name.
// principalIDOf is the stable ID of the stored principal of subject. It differs
// from the subject, so a test that confuses the two fails.
func principalIDOf(subject string) string { return "prn-id-of-" + subject }

func grantsOf(subject string) []identity.Action {
	switch subject {
	case "admin":
		return []identity.Action{read, manage, identity.ActionUnitRead, identity.ActionCollectionRead}
	case "norecord", "disabled", "nounits":
		return []identity.Action{read, manage}
	case "reader":
		return []identity.Action{read}
	case "manageonly":
		return []identity.Action{manage}
	default:
		return nil
	}
}

type testAuthn struct{}

func (testAuthn) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	if grantsOf(token) == nil {
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	return identity.Principal{
		Subject: token, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson, Credential: "",
		JobID: "",
	}, nil
}

// testAuthz allows the actions of the subject, minus the denied ones.
type testAuthz struct {
	deny map[identity.Action]bool
}

func (a testAuthz) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if slices.Contains(grantsOf(p.Subject), action) && !a.deny[action] {
		return nil
	}

	return fmt.Errorf("%w: %s may not %s on %q", identity.ErrDenied, p.Subject, action, obj.String())
}

func (testAuthz) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// recordingSender records the messages it gets and answers err.
type recordingSender struct {
	kind notify.SinkKind

	mu   sync.Mutex
	err  error
	sent []notify.Message
}

func (s *recordingSender) Kind() notify.SinkKind { return s.kind }

func (s *recordingSender) Send(_ context.Context, m notify.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// The service clears its plaintext after the send, so the recorder keeps
	// its own copy of each secret.
	copies := make([][]byte, len(m.Secrets))
	for i := range m.Secrets {
		copies[i] = bytes.Clone(m.Secrets[i])
	}

	m.Secrets = copies
	s.sent = append(s.sent, m)

	return s.err
}

func (s *recordingSender) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.sent)
}

func (s *recordingSender) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.err = err
}

// logBuffer is a log destination that tests read.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	n, err := l.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("write log: %w", err)
	}

	return n, nil
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.String()
}

type fixture struct {
	handler *apinotifications.Handler
	// served is the handler that the tests call: it fails a test when a
	// handler answers a success status that the description does not give.
	served http.Handler
	config apinotifications.Config
	store  *sqlite.Store
	// path is the file of the SQLite store, so a test can delete a namespace
	// as a delete does.
	path    string
	secrets *secret.Service
	// namespaces makes the fence of a seeded delivery.
	namespaces *namespace.Service
	hook       *recordingSender
	logs       *logBuffer
	// denied holds the actions that testAuthz refuses. A test can add one
	// while no request runs.
	denied map[identity.Action]bool
	clock  *testClock
}

// testClock is the clock of the Idempotency-Key middleware.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

// Set moves the clock to at. A test calls it while no request runs.
func (c *testClock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = at
}

// advance moves the clock by d.
func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// newFixture returns a handler over a real SQLite store, with the signed
// webhook kind served by a recording sender.
func newFixture(t *testing.T, deny ...identity.Action) fixture {
	t.Helper()

	return buildFixture(t, keyMiddleware, deny...)
}

// newFixtureWithoutKeys returns a handler with no store of replay records.
func newFixtureWithoutKeys(t *testing.T) fixture {
	t.Helper()

	return buildFixture(t, noMiddleware)
}

// keyMiddleware returns the Idempotency-Key middleware over the store.
func keyMiddleware(t *testing.T, store *sqlite.Store, clock *testClock) *idempotent.Middleware {
	t.Helper()

	idem, err := idempotent.New(idempotent.Config{
		Store:  store.Idempotency(idempotencytest.TestWrapper(t, 1)),
		Logger: slog.New(slog.DiscardHandler), Now: clock.Now, MaxBodyBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("idempotency middleware: %v", err)
	}

	return idem
}

// noMiddleware returns no middleware: the handler refuses the header.
func noMiddleware(*testing.T, *sqlite.Store, *testClock) *idempotent.Middleware { return nil }

// seedPrincipals stores the principals that write subscriptions: each has a
// stored record, so the subscription keeps its stable ID. The record of the
// caller "disabled" is disabled after it is made.
func seedPrincipals(t *testing.T, store *sqlite.Store) {
	t.Helper()

	for _, subject := range []string{"admin", "manageonly", "disabled", "nounits"} {
		id := principalIDOf(subject)

		err := store.CreatePrincipal(t.Context(), principal.Principal{
			CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), ID: id, Subject: subject, DisplayName: "",
			Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
			DisabledAt: time.Time{},
		}, storetest.ServerChange(time.Unix(0, 0), "principal:"+id))
		if err != nil {
			t.Fatalf("create principal %s: %v", subject, err)
		}

		if subject != "disabled" {
			continue
		}

		err = store.DisablePrincipal(t.Context(), id, storetest.ServerChange(time.Unix(1, 0), "principal:"+id))
		if err != nil {
			t.Fatalf("disable principal %s: %v", subject, err)
		}
	}
}

// openStore returns a SQLite store at path with the namespaces acme and
// other, and the secret service over it.
func openStore(t *testing.T, path string) (*sqlite.Store, *secret.Service, *namespace.Service) {
	t.Helper()

	store, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	namespaces, err := namespace.NewService(namespace.Config{Store: store, Now: nil, Installation: "test-region"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	for _, name := range []namespace.Name{"acme", "other"} {
		if _, err = namespaces.Create(t.Context(), name); err != nil {
			t.Fatalf("create namespace %s: %v", name, err)
		}
	}

	seedPrincipals(t, store)

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	secrets, err := secret.NewService(secret.Config{
		Keys: store, Wrapper: wrapper, Namespaces: namespaces, Now: nil, MaxBatchBytes: 0,
	})
	if err != nil {
		t.Fatalf("secret service: %v", err)
	}

	return store, secrets, namespaces
}

// scope returns the scope of the namespace acme, with its stable ID.
func (f fixture) scope(t *testing.T) notify.Scope {
	t.Helper()

	ns, err := f.namespaces.Get(t.Context(), "acme")
	if err != nil {
		t.Fatalf("namespace acme: %v", err)
	}

	return notify.NewNamespaceScope(ns.ID, ns.Name)
}

func buildFixture(
	t *testing.T, middleware func(*testing.T, *sqlite.Store, *testClock) *idempotent.Middleware,
	deny ...identity.Action,
) fixture {
	t.Helper()

	return buildFixtureWith(t, middleware, nil, deny...)
}

// buildFixtureWith is buildFixture with wrap, which a test uses to put a
// double in front of the sink store. A nil wrap keeps the store.
func buildFixtureWith(
	t *testing.T, middleware func(*testing.T, *sqlite.Store, *testClock) *idempotent.Middleware,
	wrap func(*sqlite.Store, notify.SinkStore) notify.SinkStore, deny ...identity.Action,
) fixture {
	t.Helper()

	return buildFixtureFull(t, middleware, wrap, nil, deny...)
}

// newFixtureWithSenders is newFixture with the senders extra, besides the
// recording sender of the webhook kind.
func newFixtureWithSenders(t *testing.T, extra ...notify.Sender) fixture {
	t.Helper()

	return buildFixtureFull(t, keyMiddleware, nil, extra)
}

// newFixtureWithCounter is newFixture with the counter of the shared test
// limits, built by makeCounter over the fixture clock.
func newFixtureWithCounter(
	t *testing.T, makeCounter func(now func() time.Time) authgate.FailureCounter,
) fixture {
	t.Helper()

	return buildFixtureParts(t, fixtureParts{
		middleware: keyMiddleware, wrap: nil, extra: nil, counter: makeCounter, limiter: nil,
	})
}

// newFixtureWithLimiter is newFixture with the denial limiter l.
func newFixtureWithLimiter(t *testing.T, l *denylimit.Limiter) fixture {
	t.Helper()

	return buildFixtureParts(t, fixtureParts{
		middleware: keyMiddleware, wrap: nil, extra: nil, counter: nil, limiter: l,
	})
}

// fixtureParts holds the parts of a fixture: the middleware of the
// Idempotency-Key header, the double in front of the sink store, the senders
// beside the recording sender, and the factory of the counter of the shared
// test limits. A nil part takes the default of buildFixtureParts.
type fixtureParts struct {
	middleware func(*testing.T, *sqlite.Store, *testClock) *idempotent.Middleware
	wrap       func(*sqlite.Store, notify.SinkStore) notify.SinkStore
	extra      []notify.Sender
	counter    func(now func() time.Time) authgate.FailureCounter
	// limiter is the denial limiter of the handler. Nil means the default.
	limiter *denylimit.Limiter
}

// buildFixtureFull is buildFixtureWith with the senders extra.
func buildFixtureFull(
	t *testing.T, middleware func(*testing.T, *sqlite.Store, *testClock) *idempotent.Middleware,
	wrap func(*sqlite.Store, notify.SinkStore) notify.SinkStore, extra []notify.Sender, deny ...identity.Action,
) fixture {
	t.Helper()

	parts := fixtureParts{middleware: middleware, wrap: wrap, extra: extra, counter: nil, limiter: nil}

	return buildFixtureParts(t, parts, deny...)
}

// buildFixtureParts is buildFixtureFull with the parts of a fixture.
func buildFixtureParts(t *testing.T, parts fixtureParts, deny ...identity.Action) fixture {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")
	store, secrets, namespaces := openStore(t, path)
	hook := &recordingSender{kind: notify.SinkWebhook, mu: sync.Mutex{}, err: nil, sent: nil}

	sinkStore := store.NotificationSinks()
	if parts.wrap != nil {
		sinkStore = parts.wrap(store, sinkStore)
	}

	clock := &testClock{mu: sync.Mutex{}, now: time.Now()}

	makeCounter := parts.counter
	if makeCounter == nil {
		makeCounter = func(now func() time.Time) authgate.FailureCounter {
			return authgatetest.NewMemory(now)
		}
	}

	svc, err := sinks.NewService(sinks.Config{
		Store:      sinkStore,
		Sealer:     notify.SinkSealer{Namespaces: secrets, Installation: nil},
		Namespaces: namespaces,
		Senders:    append([]notify.Sender{hook}, parts.extra...),
		Ports:      egress.Ports{},
		Counter:    makeCounter(clock.Now),
		Now:        nil,
	})
	if err != nil {
		t.Fatalf("sink service: %v", err)
	}

	subscriptions, ok := store.NotificationSinks().(notify.Subscriptions)
	if !ok {
		t.Fatal("the sink store is not a notify.Subscriptions")
	}

	subscriptionSvc, err := subscriptionsvc.NewService(subscriptionsvc.Config{
		Subscriptions: subscriptions, Deliveries: store.Notifications(), Namespaces: namespaces,
		Objects: store.Notifications(), Authorizer: testAuthz{deny: nil}, Now: clock.Now,
	})
	if err != nil {
		t.Fatalf("subscription service: %v", err)
	}

	denied := map[identity.Action]bool{}
	for _, a := range deny {
		denied[a] = true
	}

	logs := &logBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}

	cfg := apinotifications.Config{
		AddressGate:    nil,
		Sinks:          svc,
		Subscriptions:  subscriptionSvc,
		Principals:     store,
		Authenticator:  testAuthn{},
		Authorizer:     testAuthz{deny: denied},
		Audit:          store,
		Namespaces:     namespaces,
		OnAuditFailure: nil,
		DenialLimiter:  parts.limiter,
		Sessions:       nil,
		Idempotency:    parts.middleware(t, store, clock),
		Logger:         slog.New(slog.NewTextHandler(logs, nil)),
		Now:            clock.Now,
	}

	handler, err := apinotifications.NewHandler(cfg)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return fixture{
		handler:    handler,
		served:     apidesctest.CheckStatus(t, handler),
		config:     cfg,
		store:      store,
		path:       path,
		secrets:    secrets,
		namespaces: namespaces,
		hook:       hook,
		logs:       logs,
		denied:     denied,
		clock:      clock,
	}
}

// request is one call of a test.
type request struct {
	token   string
	method  string
	target  string
	body    string
	headers map[string]string
}

// response is what a call answers.
type response struct {
	code   int
	header http.Header
	body   string
}

func get(token, target string) request {
	return request{token: token, method: http.MethodGet, target: target, body: "", headers: nil}
}

func send(token, method, target, body string) request {
	return request{token: token, method: method, target: target, body: body, headers: nil}
}

// withHeader returns r with one more header.
func (r request) withHeader(key, value string) request {
	headers := map[string]string{key: value}
	maps.Copy(headers, r.headers)

	r.headers = headers

	return r
}

func keyed(r request, key string) request { return r.withHeader("Idempotency-Key", key) }

// do sends one request.
func (f fixture) do(t *testing.T, r request) response {
	t.Helper()

	var reader io.Reader = http.NoBody
	if r.body != "" {
		reader = strings.NewReader(r.body)
	}

	req := httptest.NewRequestWithContext(t.Context(), r.method, r.target, reader)
	if r.token != "" {
		req.Header.Set("Authorization", "token "+r.token)
	}

	for k, v := range r.headers {
		req.Header.Set(k, v)
	}

	rec := httptest.NewRecorder()
	f.served.ServeHTTP(rec, req)

	return response{code: rec.Code, header: rec.Header(), body: rec.Body.String()}
}

// wantCode fails the test when the answer has another status.
func wantCode(t *testing.T, what string, got response, want int) {
	t.Helper()

	if got.code != want {
		t.Errorf("%s: %d %s, want %d", what, got.code, got.body, want)
	}
}

func jsonString(t *testing.T, v any) string {
	t.Helper()

	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	return string(b)
}

// sinkWire is the part of a sink answer that the tests read.
type sinkWire struct {
	ID         string `json:"id"`
	Namespace  string `json:"namespace"`
	Kind       string `json:"kind"`
	Platform   string `json:"platform"`
	Name       string `json:"name"`
	Target     string `json:"target"`
	URLSet     bool   `json:"urlSet"`
	CreatedBy  string `json:"createdBy"`
	Version    int64  `json:"version"`
	SigningKey string `json:"signingKey"`
}

type listWire struct {
	Sinks []sinkWire `json:"sinks"`
}

func decode[T any](t *testing.T, got response) T {
	t.Helper()

	var v T
	if err := json.Unmarshal([]byte(got.body), &v); err != nil {
		t.Fatalf("decode %q: %v", got.body, err)
	}

	return v
}

func webhookBody(t *testing.T, name string) string {
	t.Helper()

	return jsonString(t, map[string]string{"kind": "webhook", "name": name, "target": webhookURL})
}

func chatBody(t *testing.T, name string) string {
	t.Helper()

	return jsonString(t, map[string]string{
		"kind": "chat", "platform": "slack", "name": name, "url": "https://hooks.slack.com/services/T0/B0/" + canary,
	})
}

// makeWebhook creates a webhook sink as admin.
func (f fixture) makeWebhook(t *testing.T) sinkWire {
	t.Helper()

	got := f.do(t, send("admin", http.MethodPost, base, webhookBody(t, "Ops")))
	wantCode(t, "create webhook", got, http.StatusCreated)

	return decode[sinkWire](t, got)
}

// makeChat creates a chat sink as admin.
func (f fixture) makeChat(t *testing.T, name string) sinkWire {
	t.Helper()

	got := f.do(t, send("admin", http.MethodPost, base, chatBody(t, name)))
	wantCode(t, "create chat", got, http.StatusCreated)

	return decode[sinkWire](t, got)
}

// entries returns the audit entries of the namespace acme, oldest first.
func (f fixture) entries(t *testing.T) []audit.Entry {
	t.Helper()

	listing, err := f.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	out := slices.Clone(listing.Entries)
	slices.SortFunc(out, func(a, b audit.Entry) int { return int(a.Sequence - b.Sequence) })

	return out
}

// sinkEntries returns the audit entries of the sink actions, oldest first.
func (f fixture) sinkEntries(t *testing.T) []audit.Entry {
	t.Helper()

	return slices.DeleteFunc(f.entries(t), func(e audit.Entry) bool { return !strings.HasPrefix(e.Action, "sink:") })
}
