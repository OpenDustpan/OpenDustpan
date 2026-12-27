package notifydispatch_test

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/notifydispatch"
	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/secret"
)

var (
	errCannotDecide = errors.New("cannot decide")
	errDown         = errors.New("down")
	errLeaky        = errors.New("dial https://hooks.example.com/hook token-secret")
)

// testNow is the injected clock of every test: no test reads the wall clock.
func testNow() time.Time { return time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC) }

// temporaryFailure returns a temporary failure of a sender.
func temporaryFailure(cause error) error { return errors.Join(cause, notify.ErrTemporary) }

// notifStore is the part of the notification store that the dispatcher uses.
type notifStore interface {
	notify.Outbox
	notify.Subscriptions
	notify.Deliveries
	notify.Fetcher
	notify.FilterObjects
}

type testReader struct {
	allow map[string]bool
	err   error
}

func (r testReader) CanRead(_ context.Context, id string, _ notify.Notification) (bool, error) {
	if r.err != nil {
		return false, r.err
	}

	return r.allow[id], nil
}

func (r testReader) ScopeRefusal(_ context.Context, id string, _ notify.Scope) (string, error) {
	if r.err != nil || r.allow[id] {
		return "", r.err
	}

	return notify.ReasonCreatorAccess, nil
}

func allowAlice() testReader {
	return testReader{allow: map[string]bool{aliceID: true}, err: nil}
}

func denyAll() testReader {
	return testReader{allow: map[string]bool{}, err: nil}
}

func failReader(err error) testReader {
	return testReader{allow: nil, err: err}
}

type testFencer struct {
	fence namespace.Fence
	err   error
}

func (f testFencer) Fence(_ context.Context, _ notify.Scope) (namespace.Fence, error) {
	if f.err != nil {
		return namespace.Fence{}, f.err
	}

	return f.fence, nil
}

type fakeScopeSealer struct{}

func (fakeScopeSealer) Encrypt(_ context.Context, _ secret.Scope, ps [][]byte) ([][]byte, error) {
	out := make([][]byte, len(ps))
	for i, p := range ps {
		out[i] = append([]byte(nil), p...)
	}

	return out, nil
}

func (fakeScopeSealer) Decrypt(_ context.Context, _ secret.Scope, cs [][]byte) ([][]byte, error) {
	out := make([][]byte, len(cs))
	for i, c := range cs {
		out[i] = append([]byte(nil), c...)
	}

	return out, nil
}

type fakeInstallSealer struct{}

func (fakeInstallSealer) Seal(_ context.Context, _ string, p []byte) ([]byte, error) {
	return append([]byte(nil), p...), nil
}

func (fakeInstallSealer) Open(_ context.Context, _ string, c []byte) ([]byte, error) {
	return append([]byte(nil), c...), nil
}

func testSealer() notify.SinkSealer {
	return notify.SinkSealer{Namespaces: fakeScopeSealer{}, Installation: fakeInstallSealer{}}
}

// recorder keeps the messages that a fakeSender got.
type recorder struct {
	mu   sync.Mutex
	msgs []notify.Message
}

func newRecorder() *recorder { return &recorder{mu: sync.Mutex{}, msgs: nil} }

func (r *recorder) add(m notify.Message) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
}

func (r *recorder) all() []notify.Message {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]notify.Message(nil), r.msgs...)
}

type fakeSender struct {
	err error
	rec *recorder
}

func (fakeSender) Kind() notify.SinkKind { return notify.SinkWebhook }

func (f fakeSender) Send(_ context.Context, m notify.Message) error {
	if f.rec != nil {
		f.rec.add(m)
	}

	return f.err
}

func webhookSenders(s notify.Sender) map[notify.SinkKind]notify.Sender {
	return map[notify.SinkKind]notify.Sender{notify.SinkWebhook: s}
}

// rig is one store with one namespace and the settings of one dispatcher.
// A test changes a field, then calls dispatcher.
type rig struct {
	t       *testing.T
	st      notifStore
	scope   notify.Scope
	fence   namespace.Fence
	reader  notify.Reader
	fencer  notifydispatch.Fencer
	sealer  notify.SinkSealer
	senders map[notify.SinkKind]notify.Sender
	now     time.Time
	log     *slog.Logger
}

func newRig(t *testing.T) *rig {
	t.Helper()
	s, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	return rigOn(t, s, s.Notifications())
}

// newPostgresRig returns a rig on a new PostgreSQL database.
func newPostgresRig(t *testing.T) *rig {
	t.Helper()

	base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
	if base == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL case")
	}

	// This package has no migrated template: Open migrates an empty database.
	u, err := url.Parse(pgtest.MigratedURLWithTimeout(t, base, "template0", time.Minute))
	if err != nil {
		t.Fatal("the URL of the clone does not parse")
	}

	q := u.Query()
	q.Set("search_path", "public")
	u.RawQuery = q.Encode()

	s, err := postgres.Open(t.Context(), u.String())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	t.Cleanup(s.Close)

	return rigOn(t, s, s.Notifications())
}

// namespaceMaker creates the namespace of a rig.
type namespaceMaker interface {
	CreateNamespace(ctx context.Context, ns namespace.Namespace) error
}

// rigOn returns a rig with a new namespace on the store st of the database s.
func rigOn(t *testing.T, s namespaceMaker, st notifStore) *rig {
	t.Helper()

	ns := namespace.Namespace{
		CreatedAt: testNow(), ID: "ns-shop", Name: "shop", PrimaryInstallation: "eu-west",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}
	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	return &rig{
		t: t, st: st, scope: notify.NewNamespaceScope(ns.ID, ns.Name), fence: ns.Fence(),
		reader: allowAlice(), fencer: testFencer{fence: ns.Fence(), err: nil}, sealer: testSealer(),
		senders: map[notify.SinkKind]notify.Sender{}, now: testNow(), log: slog.New(slog.DiscardHandler),
	}
}

// useServer moves the rig to the server scope.
func (r *rig) useServer() {
	r.scope = notify.ServerScope()
	var zero namespace.Fence
	r.fence = zero
	r.fencer = testFencer{fence: r.fence, err: nil}
}

func (r *rig) entry() audit.Entry {
	return audit.Entry{
		At: testNow(), Namespace: r.scope.Name(), Subject: "alice", IDPSubject: "", TokenID: "",
		Action: "subscription:create", Object: r.scope.String(), Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "",
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "",
		Reason: "", Origin: nil,
	}
}

func (r *rig) dispatcher() *notifydispatch.Dispatcher {
	r.t.Helper()
	now := r.now
	d, err := notifydispatch.New(notifydispatch.Config{
		Outbox: r.st, Subscriptions: r.st, Deliveries: r.st, Fetcher: r.st,
		Reader: r.reader, Objects: r.st, Fencer: r.fencer, Sealer: r.sealer, Senders: r.senders,
		Ports: egress.Ports{}, Actor: "@server", Now: func() time.Time { return now },
		Logger: r.log,
	})
	if err != nil {
		r.t.Fatalf("New: %v", err)
	}

	return d
}

// runOnce runs one round and fails the test on an error.
func (r *rig) runOnce() {
	r.t.Helper()
	if err := r.dispatcher().RunOnce(r.t.Context()); err != nil {
		r.t.Fatalf("RunOnce: %v", err)
	}
}

// tryRun runs one round of d and logs its error: the test checks the stored
// result, not the error.
func (r *rig) tryRun(d *notifydispatch.Dispatcher) {
	r.t.Helper()
	if err := d.RunOnce(r.t.Context()); err != nil {
		r.t.Logf("RunOnce: %v", err)
	}
}

// sink returns a webhook sink of the scope of the rig.
func (r *rig) sink(id string) notify.Sink {
	return notify.Sink{
		ID: id, Scope: r.scope, Kind: notify.SinkWebhook, Name: "Ops", Platform: "", Target: "hooks.example.com",
		SecretRefs: []string{"itm-" + id + "-a", "itm-" + id + "-b"}, CreatedBy: "alice", Version: 0,
	}
}

// putSink seals the URL target for sink and stores both.
func (r *rig) putSink(sink notify.Sink, target string) {
	r.t.Helper()
	secs := []notify.SinkSecret{{Ref: sink.SecretRefs[0], Value: []byte(target)}}
	if sink.Kind == notify.SinkWebhook {
		secs = append(secs, notify.SinkSecret{Ref: sink.SecretRefs[1], Value: []byte("key")})
	}
	sealed, err := testSealer().Seal(r.t.Context(), sink, secs)
	if err != nil {
		r.t.Fatalf("Seal: %v", err)
	}
	if err := r.st.PutSink(r.t.Context(), sink, sealed, r.fence, r.entry()); err != nil {
		r.t.Fatalf("PutSink: %v", err)
	}
}

// addSink stores the webhook sink id.
func (r *rig) addSink(id string) {
	r.t.Helper()
	r.putSink(r.sink(id), "https://hooks.example.com/hook")
}

// aliceID is the stable principal ID of the person of the tests. A
// subscription keeps it as its creator, and each delivery as its principal.
const aliceID = "prn-alice"

// sub returns an active subscription that selects every notification.
func (r *rig) sub(id, sink string) notify.Subscription {
	return notify.Subscription{
		ID: id, Scope: r.scope, Sink: sink,
		Filter: notify.Filter{Types: nil, Objects: nil, Tools: nil, MinSeverity: 0},
		State:  notify.SubscriptionStateActive, Reason: "", CreatedBy: aliceID, Version: 0,
	}
}

func (r *rig) putSub(sub notify.Subscription) {
	r.t.Helper()
	if err := r.st.PutSubscription(r.t.Context(), sub, r.fence, r.entry()); err != nil {
		r.t.Fatalf("PutSubscription: %v", err)
	}
}

// note returns a notification of the scope at the time of the rig.
func (r *rig) note(id string) notify.Notification {
	return notify.Notification{
		ID: id, Type: notify.JobFailed, Scope: r.scope, Object: "opentofu:shop/net", ObjectID: "u-1",
		Subject: "alice", Agent: "", Severity: notify.SeverityWarning, Summary: "fail", Links: nil,
		Attributes: nil, Recipients: nil, DedupeKey: id, At: r.now, Sequence: 0,
	}
}

func (r *rig) append(n notify.Notification) {
	r.t.Helper()
	if err := r.st.Append(r.t.Context(), r.fence, []notify.Notification{n.Fit()}); err != nil {
		r.t.Fatalf("Append: %v", err)
	}
}

// delivery returns a pending delivery of ntf-1 that is due at the time of the rig.
func (r *rig) delivery(id, sub, sink string) notify.Delivery {
	return notify.Delivery{
		ID: id, Notification: "ntf-1", Scope: r.scope, Subscription: sub, Sink: sink, Contact: "",
		Principal: aliceID, State: notify.DeliveryPending, Attempts: 0, CreatedAt: r.now, Redeliveries: 0,
		NextAt: r.now, LastError: "", DeliveredAt: time.Time{}, Owner: "", LeaseUntil: time.Time{}, Version: 0,
	}
}

func (r *rig) enqueue(d notify.Delivery) {
	r.t.Helper()

	routed, err := r.st.Subscriptions(r.t.Context(), r.scope)
	if err != nil {
		r.t.Fatalf("Subscriptions: %v", err)
	}

	if err := r.st.Enqueue(r.t.Context(), r.fence, []notify.Delivery{d}, routed); err != nil {
		r.t.Fatalf("Enqueue: %v", err)
	}
}

// moveCursorPast marks the notifications of the scope as routed.
func (r *rig) moveCursorPast() {
	r.t.Helper()
	after, err := r.st.After(r.t.Context(), r.scope, 0, 10)
	if err != nil || len(after) != 1 {
		r.t.Fatalf("After = %v (%v), want one", after, err)
	}
	move := notify.CursorMove{Name: notifydispatch.CursorName, Scope: r.scope, From: 0, To: after[0].Sequence}
	if err := r.st.MoveCursor(r.t.Context(), r.fence, move); err != nil {
		r.t.Fatalf("MoveCursor: %v", err)
	}
}

func (r *rig) history(sub string) []notify.Delivery {
	r.t.Helper()
	hist, err := r.st.History(r.t.Context(), r.scope, sub, nil, 10)
	if err != nil {
		r.t.Fatalf("History %s: %v", sub, err)
	}

	return hist
}

func (r *rig) cursor() int64 {
	r.t.Helper()
	cur, err := r.st.Cursor(r.t.Context(), notifydispatch.CursorName, r.scope)
	if err != nil {
		r.t.Fatalf("Cursor: %v", err)
	}

	return cur
}

func (r *rig) subscriptions() []notify.Subscription {
	r.t.Helper()
	subs, err := r.st.Subscriptions(r.t.Context(), r.scope)
	if err != nil {
		r.t.Fatalf("Subscriptions: %v", err)
	}

	return subs
}

func (r *rig) outbox() []notify.Notification {
	r.t.Helper()
	after, err := r.st.After(r.t.Context(), r.scope, 0, 100)
	if err != nil {
		r.t.Fatalf("After: %v", err)
	}

	return after
}

// seed stores the sink snk-1, the subscription sub-1 and the notification ntf-1.
func (r *rig) seed() {
	r.t.Helper()
	r.addSink("snk-1")
	r.putSub(r.sub("sub-1", "snk-1"))
	r.append(r.note("ntf-1"))
}
