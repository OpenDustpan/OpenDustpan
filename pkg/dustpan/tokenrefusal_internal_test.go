package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var (
	errAuditDown = errors.New("audit down")
	errTokenRead = errors.New("store down")
)

// recordingServerStore records the entries that it gets, or fails.
type recordingServerStore struct {
	audit.ServerStore

	err     error
	mu      sync.Mutex
	entries []audit.Entry
}

func newRecordingStore(err error) *recordingServerStore {
	return &recordingServerStore{ServerStore: nil, err: err, mu: sync.Mutex{}, entries: nil}
}

func (r *recordingServerStore) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.err != nil {
		return audit.Entry{}, r.err
	}

	r.entries = append(r.entries, e)

	return e, nil
}

func (r *recordingServerStore) got() []audit.Entry {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]audit.Entry(nil), r.entries...)
}

// answerAuthenticator answers a fixed error.
type answerAuthenticator struct{ err error }

func (a answerAuthenticator) AuthenticateToken(context.Context, string) (identity.Principal, error) {
	return identity.Principal{}, a.err
}

func refusalCtx(t *testing.T) context.Context {
	t.Helper()

	ctx := requestid.WithContext(t.Context(), "req-refusal-1")

	return clientip.WithAddr(ctx, netip.MustParseAddr("192.0.2.9"))
}

// refusalRig is a decorator over a recording store, and its failure count.
type refusalRig struct {
	decorator tokenRefusalAudit
	store     *recordingServerStore
	failures  *int
}

func newRefusalRig(next identity.Authenticator, store *recordingServerStore) refusalRig {
	failures := new(int)

	return refusalRig{
		store: store, failures: failures,
		decorator: tokenRefusalAudit{
			next: next, store: store, queue: newRefusalQueue(defaultDenialLimiter()),
			logger:    slog.New(slog.DiscardHandler),
			now:       func() time.Time { return time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC) },
			onFailure: func() { *failures++ },
		},
	}
}

// got waits for the writes after the answers and returns the entries.
func (r refusalRig) got() []audit.Entry {
	r.decorator.queue.wait(context.Background())

	return r.store.got()
}

// TestTokenRefusalAuditDecorator sends refused values to the decorator over
// the real token service and checks the entries that it writes.
func TestTokenRefusalAuditDecorator(t *testing.T) {
	t.Parallel()

	f := newBudgetFixture(t)
	f.ended.revoke(t)

	for name, check := range map[string]func(*testing.T, *budgetFixture){
		"revoked token writes the reason and the token ID":                         checkRevokedEntry,
		"unknown secret-form values write an entry with no token ID":               checkUnknownEntries,
		"hostile input never appears in the entry":                                 checkHostileInput,
		"no entry for a value that is not a secret, a rate limit or a store error": checkNoEntry,
		"a failed audit write keeps the refusal and counts":                        checkFailedWrite,
		"a valid token writes no entry":                                            checkValidWritesNone,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			check(t, &f)
		})
	}
}

// noServerScope is a namespace store that keeps no server scope: it has no
// AppendServer.
type noServerScope struct {
	namespace.Store
}

// TestAccessTokenGatesNeedTheServerScope proves that the access token gates
// fail closed over a store that cannot write the entry of a refusal: no gate
// serves an access token with no audit of its refusals.
func TestAccessTokenGatesNeedTheServerScope(t *testing.T) {
	t.Parallel()

	f := newBudgetFixture(t)

	cfg := defaultSettings()
	cfg.namespaceStore = noServerScope{Store: f.cfg.namespaceStore}
	cfg.logger, cfg.now = f.cfg.logger, f.cfg.now

	env := newGateEnv(cfg)
	if env.refusals != nil {
		t.Fatal("the gate env has a refusal audit over a store with no server scope")
	}

	gate, _, err := newAccessTokenGates(f.tokens, env)
	if !errors.Is(err, ErrMissingOption) || gate != nil {
		t.Fatalf("newAccessTokenGates = %v, %v, want no gate and ErrMissingOption", gate, err)
	}

	chain, _, err := gatedAuthenticator(refuseAll{}, f.tokens, nil, env)
	if !errors.Is(err, ErrMissingOption) || chain != nil {
		t.Fatalf("gatedAuthenticator = %v, %v, want no chain and ErrMissingOption", chain, err)
	}
}

func checkRevokedEntry(t *testing.T, f *budgetFixture) {
	t.Helper()

	rig := newRefusalRig(f.tokens, newRecordingStore(nil))

	_, err := rig.decorator.AuthenticateToken(refusalCtx(t), f.valid)
	if !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("err = %v, want ErrUnauthenticated", err)
	}

	entries := rig.got()
	if len(entries) != 1 {
		t.Fatalf("%d entries, want 1", len(entries))
	}

	e := entries[0]

	got := []string{
		e.Action, string(e.Outcome), e.Namespace.String(), e.Reason, e.TokenID, e.Subject, e.SourceIP, e.RequestID,
		string(e.Channel),
	}
	want := []string{
		accesstoken.ActionAuthenticate, string(audit.OutcomeDenied), audit.ServerScope.String(),
		string(accesstoken.ReasonRevoked), f.ended.id, "token:" + f.ended.id, "192.0.2.9", "req-refusal-1",
		string(audit.ChannelAPI),
	}

	if !slices.Equal(got, want) {
		t.Fatalf("entry fields = %q, want %q", got, want)
	}

	if validErr := e.Validate(); validErr != nil {
		t.Fatalf("entry does not validate: %v", validErr)
	}

	if strings.Contains(fmt.Sprintf("%+v", e), f.valid) {
		t.Fatalf("entry holds the secret: %+v", e)
	}
}

func checkUnknownEntries(t *testing.T, f *budgetFixture) {
	t.Helper()

	rig := newRefusalRig(f.tokens, newRecordingStore(nil))

	for i := range 50 {
		raw := accesstoken.SecretPrefix + fmt.Sprintf("%043d", i)
		if _, err := rig.decorator.AuthenticateToken(refusalCtx(t), raw); !errors.Is(err, identity.ErrUnauthenticated) {
			t.Fatalf("err = %v, want ErrUnauthenticated", err)
		}
	}

	entries := rig.got()
	if len(entries) != 1 {
		t.Fatalf("%d entries, want 1 for one client in one window", len(entries))
	}

	e := &entries[0]
	if e.Reason != string(accesstoken.ReasonUnknown) || e.TokenID != "" || e.Subject != "token:unknown" {
		t.Fatalf("entry = %+v", *e)
	}
}

func checkHostileInput(t *testing.T, f *budgetFixture) {
	t.Helper()

	rig := newRefusalRig(f.tokens, newRecordingStore(nil))

	for _, raw := range []string{
		accesstoken.SecretPrefix + "A\r\nforged: line" + strings.Repeat("B", 40),
		accesstoken.SecretPrefix + strings.Repeat("C", 5000),
		f.valid,
	} {
		if _, err := rig.decorator.AuthenticateToken(refusalCtx(t), raw); err == nil {
			t.Fatal("a hostile value authenticated")
		}
	}

	entries := rig.got()
	for i := range entries {
		e := &entries[i]
		text := fmt.Sprintf("%+v", *e)

		if strings.ContainsAny(text, "\r\n") || strings.Contains(text, f.valid) ||
			strings.Contains(text, "forged") || strings.Contains(text, "CCCC") {
			t.Fatalf("entry holds the input: %+v", *e)
		}

		if !accesstoken.Reason(e.Reason).Valid() {
			t.Fatalf("reason %q is not in the closed list", e.Reason)
		}
	}

	checkForgedRefusal(t)
}

// checkForgedRefusal sends a refusal with a reason outside the closed list and
// a token ID with CR and LF to the decorator, as if the service failed to build
// it with refuse.
func checkForgedRefusal(t *testing.T) {
	t.Helper()

	forged := &accesstoken.RefusalError{Reason: "x\r\nforged-reason", TokenID: "a\r\nforged-id"}
	rig := newRefusalRig(answerAuthenticator{err: forged}, newRecordingStore(nil))

	if _, err := rig.decorator.AuthenticateToken(refusalCtx(t), guess()); !errors.Is(err, forged) {
		t.Fatalf("err = %v, want the forged refusal unchanged", err)
	}

	entries := rig.got()
	if len(entries) != 1 {
		t.Fatalf("%d entries, want 1", len(entries))
	}

	e := entries[0]
	if e.Reason != unlistedReason || e.TokenID != "" || e.Subject != "token:unknown" {
		t.Fatalf("entry of the forged refusal = %+v, want the reason %q and no token ID", e, unlistedReason)
	}

	if text := fmt.Sprintf("%+v", e); strings.ContainsAny(text, "\r\n") || strings.Contains(text, "forged") {
		t.Fatalf("entry holds the forged text: %+v", e)
	}
}

// TestRefusalAuditTokenID checks the ID in both fields of the stored denial.
// The ID comes from the store, even when the client sent a well-formed secret.
func TestRefusalAuditTokenID(t *testing.T) {
	t.Parallel()

	const prefix = "tok-"
	limit := prefix + strings.Repeat("a", 64-len(prefix))

	for name, id := range map[string]string{
		"NUL": "tok-1\x00abc", "tab": "tok-1\tabc", "LF": "tok-1\nabc", "CR": "tok-1\rabc",
		"ESC": "tok-1\x1babc", "unit separator": "tok-1\x1fabc", "DEL": "tok-1\x7fabc",
		"first C1": "tok-1\u0080abc", "next line": "tok-1\u0085abc", "last C1": "tok-1\u009fabc",
		"line separator": "tok-1\u2028abc", "paragraph separator": "tok-1\u2029abc",
		"direction override": "tok-1\u202eabc", "invalid UTF-8": "tok-1\xffabc",
		"65 bytes": limit + "b", "65 bytes in 64 runes": limit[:63] + "\u00e9",
		"space": "tok-1 abc", "quote": `tok-1"abc`, "markup": "tok-<b>1</b>",
		"reference": "tok-1#token:other", "Cyrillic homoglyph": "t\u043ek-1abc",
		"no-break space": "tok-1\u00a0abc", "replacement": "tok-1\ufffdabc", "no prefix": "1abc",
		"other prefix": "acc-1",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkRefusalID(t, id, "", "token:unknown")
		})
	}

	t.Run("64 bytes", func(t *testing.T) {
		t.Parallel()
		checkRefusalID(t, limit, limit, "token:"+limit)
	})
}

// checkRefusalID sends a refusal with the token ID id to the decorator, as if
// the token service and the store both failed to keep the ID safe. It checks
// that the entry holds wantID and wantSubject and keeps the reason, and that a
// refused id reaches no other field of the entry.
func checkRefusalID(t *testing.T, id, wantID, wantSubject string) {
	t.Helper()
	refusal := &accesstoken.RefusalError{Reason: accesstoken.ReasonExpired, TokenID: id}
	rig := newRefusalRig(answerAuthenticator{err: refusal}, newRecordingStore(nil))
	if _, err := rig.decorator.AuthenticateToken(refusalCtx(t), guess()); !errors.Is(err, refusal) {
		t.Fatalf("err = %v, want the refusal unchanged", err)
	}
	entries := rig.got()
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want one", len(entries))
	}
	e := &entries[0]
	if e.TokenID != wantID || e.Subject != wantSubject || e.Reason != string(accesstoken.ReasonExpired) {
		t.Fatalf(
			"got ID %q, subject %q, reason %q, want %q, %q, expired",
			e.TokenID,
			e.Subject,
			e.Reason,
			wantID,
			wantSubject,
		)
	}
	if wantID == "" && strings.Contains(fmt.Sprintf("%+v", *e), id) {
		t.Fatal("unsafe ID reached another entry field")
	}
}

func checkNoEntry(t *testing.T, f *budgetFixture) {
	t.Helper()

	for name, tc := range map[string]struct {
		next identity.Authenticator
		raw  string
		want error
	}{
		"not a secret": {next: f.tokens, raw: "hunter2", want: identity.ErrUnauthenticated},
		"empty":        {next: f.tokens, raw: "", want: identity.ErrUnauthenticated},
		"rate limit": {
			next: answerAuthenticator{err: identity.ErrRateLimited}, raw: guess(), want: identity.ErrRateLimited,
		},
		"store error": {next: answerAuthenticator{err: errTokenRead}, raw: guess(), want: errTokenRead},
	} {
		rig := newRefusalRig(tc.next, newRecordingStore(nil))

		if _, err := rig.decorator.AuthenticateToken(refusalCtx(t), tc.raw); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}

		if n := len(rig.got()); n != 0 {
			t.Errorf("%s: %d entries, want none", name, n)
		}
	}
}

func checkFailedWrite(t *testing.T, f *budgetFixture) {
	t.Helper()

	rig := newRefusalRig(f.tokens, newRecordingStore(errAuditDown))

	var logs lockedBuffer

	rig.decorator.logger = slog.New(slog.NewTextHandler(&logs, nil))

	_, err := rig.decorator.AuthenticateToken(refusalCtx(t), guess())

	refusal, isRefusal := accesstoken.AsRefusal(err)
	if !isRefusal || refusal == nil || !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("err = %v, want the refusal", err)
	}

	rig.decorator.queue.wait(t.Context())

	if *rig.failures != 1 {
		t.Fatalf("failure count = %d, want 1", *rig.failures)
	}

	text := logs.String()
	if strings.Count(text, "audit write of a refused access token failed") != 1 ||
		!strings.Contains(text, errAuditDown.Error()) {
		t.Fatalf("log = %q, want one line of the failed write with its error", text)
	}
}

// lockedBuffer is a log buffer that is safe for parallel writes.
type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	n, err := b.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("write log: %w", err)
	}

	return n, nil
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func checkValidWritesNone(t *testing.T, _ *budgetFixture) {
	t.Helper()

	rig := newRefusalRig(answerAuthenticator{err: nil}, newRecordingStore(nil))

	if _, err := rig.decorator.AuthenticateToken(refusalCtx(t), guess()); err != nil {
		t.Fatalf("err = %v", err)
	}

	if n := len(rig.got()); n != 0 {
		t.Fatalf("%d entries, want none", n)
	}
}

// ctxStrictStore is an audit.ServerStore that refuses a write whose context is
// done, as a store with a canceled request would.
type ctxStrictStore struct {
	audit.ServerStore

	mu      sync.Mutex
	entries []audit.Entry
}

func (s *ctxStrictStore) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, fmt.Errorf("append: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.entries = append(s.entries, e)

	return e, nil
}

// TestRefusalEntrySurvivesACanceledRequest proves that the audit write of a
// refusal does not follow the cancel of the request: a client that closes its
// connection cannot drop the entry. Layer: the decorator. Write with the
// context of the request in place of the detached one and this test fails with
// no entry and one counted failure.
func TestRefusalEntrySurvivesACanceledRequest(t *testing.T) {
	t.Parallel()

	store := &ctxStrictStore{ServerStore: nil, mu: sync.Mutex{}, entries: nil}
	failures := 0

	decorator := tokenRefusalAudit{
		next:  answerAuthenticator{err: &accesstoken.RefusalError{Reason: accesstoken.ReasonExpired, TokenID: "acc-1"}},
		store: store, queue: newRefusalQueue(defaultDenialLimiter()), logger: slog.New(slog.DiscardHandler),
		now:       func() time.Time { return time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC) },
		onFailure: func() { failures++ },
	}

	ctx, cancel := context.WithCancel(refusalCtx(t))
	cancel()

	if _, err := decorator.AuthenticateToken(ctx, guess()); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("err = %v, want ErrUnauthenticated", err)
	}

	decorator.queue.wait(t.Context())

	if len(store.entries) != 1 || failures != 0 {
		t.Fatalf("entries = %d, failures = %d; want one entry and no failure for a canceled request",
			len(store.entries), failures)
	}
}

// TestGateEnvCountsAFailedRefusalWrite proves the wiring of newGateEnv: a failed
// audit write of a refusal adds one to the audit append failure counter of the
// server. Remove the onFailure line of newGateEnv and the counter stays 0.
func TestGateEnvCountsAFailedRefusalWrite(t *testing.T) {
	t.Parallel()

	cfg := defaultSettings()
	cfg.logger = slog.New(slog.DiscardHandler)
	cfg.namespaceStore = failingNamespaceStore{Store: nil, ServerStore: newRecordingStore(errAuditDown)}
	cfg.observed = metrics.NewServerMetrics("test", time.Unix(1_700_000_000, 0))
	cfg.now = func() time.Time { return time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC) }

	env := newGateEnv(cfg)
	if env.refusals == nil {
		t.Fatal("no refusal decorator: the store keeps no server scope")
	}

	decorator := *env.refusals
	decorator.next = answerAuthenticator{
		err: &accesstoken.RefusalError{Reason: accesstoken.ReasonExpired, TokenID: "acc-1"},
	}

	if _, err := decorator.AuthenticateToken(refusalCtx(t), guess()); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("err = %v, want ErrUnauthenticated: a failed write keeps the 401", err)
	}

	decorator.queue.wait(t.Context())

	var text strings.Builder
	if err := cfg.observed.Registry().Write(&text); err != nil {
		t.Fatalf("write the metrics: %v", err)
	}

	if !strings.Contains(text.String(), "dustpan_audit_append_failures_total 1") {
		t.Fatalf("metrics = %q, want dustpan_audit_append_failures_total 1", text.String())
	}
}

// failingNamespaceStore is a namespace store that keeps a server scope that
// fails.
type failingNamespaceStore struct {
	namespace.Store
	audit.ServerStore
}
