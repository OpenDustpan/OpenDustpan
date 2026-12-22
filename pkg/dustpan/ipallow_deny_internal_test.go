package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/allowlistswitch"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// TestAllowlistRequestSkipsProbes is the hostile test of the request filter:
// a health probe with a credential stays outside the list, so a stopped
// database cannot turn a readiness answer of 503 into a 403. Each other path
// that carries a credential stays inside the list. It fails if the filter
// stops treating the probe paths as exempt, or exempts a path near them.
func TestAllowlistRequestSkipsProbes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		target string
		want   bool
	}{
		{"/health/live", false},
		{"/health/ready", false},
		{"/health/ready/database", false},
		{"/health/ready/", true},
		{"/health/ready/a/b", true},
		{"/health/../api/dustpan/v1/namespaces", true},
		{"/health//ready", true},
		{"/health/ready/../x", true},
		{"/health/readyX", true},
		{"/health/ready/database/", true},
		{"/health/livez", true},
		{"/HEALTH/ready", true},
		{"/Health/Live", true},
		{"/health/READY", true},
		{"/health%2Fready", true},
		{"/health%2flive", true},
		{"/health/ready%2Fdatabase", true},
		{"/health/%72eady", true},
		{"/api/server/metrics", true},
		{"/api/dustpan/v1/namespaces", true},
	}

	for _, tc := range tests {
		t.Run(tc.target, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.target, http.NoBody)
			r.Header.Set("Authorization", "Bearer token")

			if got := allowlistRequest(r); got != tc.want {
				t.Fatalf("allowlistRequest(%q) = %t, want %t", tc.target, got, tc.want)
			}
		})
	}
}

var (
	errStoreDown     = errors.New("database unavailable")
	errDriver        = errors.New("driver")
	errOutageLikeTxt = errors.New("database unavailable: connection")
)

// countingAuthn counts the token checks. A check of a real token store
// updates the last-used time of the token, so a call here is that update.
type countingAuthn struct {
	calls atomic.Int32
}

// AuthenticateToken implements identity.Authenticator.
func (a *countingAuthn) AuthenticateToken(context.Context, string) (identity.Principal, error) {
	a.calls.Add(1)

	var principal identity.Principal
	principal.Subject = "alice"

	return principal, nil
}

// failingSettingsStore is a setting.Store whose Load fails from call number
// failFrom on (1 is the first call) and returns values before that. It fails
// with err, or with errStoreDown when err is nil.
type failingSettingsStore struct {
	setting.Store

	values   map[string]string
	err      error
	failFrom int32
	calls    atomic.Int32
}

// Load implements setting.Store.
func (s *failingSettingsStore) Load(context.Context, setting.Scope) (setting.Stored, error) {
	if s.calls.Add(1) >= s.failFrom {
		if s.err != nil {
			return setting.Stored{}, s.err
		}

		return setting.Stored{}, errStoreDown
	}

	return setting.Stored{Values: s.values, Revision: 1, Digest: ""}, nil
}

// recordingServer keeps the entries that the gate appends to the server scope.
type recordingServer struct {
	mu      sync.Mutex
	entries []audit.Entry
}

// AppendServer implements audit.ServerStore.
func (s *recordingServer) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.entries = append(s.entries, e)

	return e, nil
}

// newTestGate returns an allowlist request gate over store.
func newTestGate(t *testing.T, store setting.Store) allowlistRequestGate {
	t.Helper()

	registry, err := setting.NewRegistry(ipallow.SettingDeclarations())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	return allowlistRequestGate{
		settings: setting.NewService(store, registry, nil, nil, nil),
		audit:    nil, limiter: nil, now: nil, logger: slog.New(slog.DiscardHandler),
	}
}

// TestAllowlistGateFailsClosed is the hostile test of each fail-closed branch
// of the gate: a failed read of the enabled setting, a failed read of the
// list and a stored list that does not decode each deny an address that the
// stored list would admit. It fails when any one branch answers allow.
func TestAllowlistGateFailsClosed(t *testing.T) {
	t.Parallel()

	inside := netip.MustParseAddr("198.51.100.7")

	tests := []struct {
		name     string
		values   map[string]string
		failFrom int32
	}{
		{"enabled read fails", map[string]string{
			ipallow.SettingEnabled: "true", ipallow.SettingInstallation: "198.51.100.0/24",
		}, 1},
		{"list read fails", map[string]string{
			ipallow.SettingEnabled: "true", ipallow.SettingInstallation: "198.51.100.0/24",
		}, 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gate := newTestGate(
				t,
				&failingSettingsStore{
					Store:    nil,
					err:      nil,
					values:   tc.values,
					failFrom: tc.failFrom,
					calls:    atomic.Int32{},
				},
			)
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
			r.Header.Set("Authorization", "Bearer token")

			checker := gate.checker(t.Context(), r)
			if checker == nil {
				t.Fatal("checker = nil, want a checker that denies")
			}

			if decision := checker.check(t.Context(), inside); !decision.Denied {
				t.Fatalf("decision = %+v, want a denial", decision)
			}
		})
	}

	// The settings layer ignores a stored value that its check refuses, so
	// the decode branch gets its own test on the value.
	for _, value := range []string{"", "not-a-cidr", "198.51.100.0/24,bad", "10.0.0.0/33"} {
		t.Run("stored list does not decode: "+value, func(t *testing.T) {
			t.Parallel()

			gate := newTestGate(
				t,
				&failingSettingsStore{Store: nil, err: nil, values: nil, failFrom: 1 << 20, calls: atomic.Int32{}},
			)

			decision := gate.installationChecker(t.Context(), value, nil).check(t.Context(), inside)
			if !decision.Denied {
				t.Fatalf("decision = %+v, want a denial", decision)
			}
		})
	}

	t.Run("control: stored list admits", func(t *testing.T) {
		t.Parallel()

		gate := newTestGate(
			t,
			&failingSettingsStore{Store: nil, err: nil, calls: atomic.Int32{}, values: map[string]string{
				ipallow.SettingEnabled: "true", ipallow.SettingInstallation: "198.51.100.0/24",
			}, failFrom: 1 << 20},
		)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
		r.Header.Set("Authorization", "Bearer token")

		if decision := gate.checker(t.Context(), r).check(t.Context(), inside); decision.Denied {
			t.Fatalf("decision = %+v, want the stored list to admit", decision)
		}
	})
}

// TestAdmitProbeUsesNoToken is the hostile test of the admit step: a token
// from an address that the list refuses, sent to a probe path, is never
// checked, so its last-used time does not change. The same token on another
// path from the same address is refused before the token store. It fails if
// admit authenticates on a probe path.
func TestAdmitProbeUsesNoToken(t *testing.T) {
	t.Parallel()

	refused := netip.MustParseAddr("203.0.113.9")
	store := &failingSettingsStore{Store: nil, err: nil, calls: atomic.Int32{}, values: map[string]string{
		ipallow.SettingEnabled: "true", ipallow.SettingInstallation: "198.51.100.0/24",
	}, failFrom: 1 << 20}

	for _, target := range []string{"/health/ready", "/health/live", "/health/ready/database"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()

			authn := &countingAuthn{calls: atomic.Int32{}}
			caller := requestCaller{
				acceptsBasic: nil,
				jobRoutes:    noJobRoutes(),
				authn:        authn,
				allow:        newTestGate(t, store),
			}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
			r.Header.Set("Authorization", "Bearer token")

			got := caller.admit(httptest.NewRecorder(), r, refused, slog.New(slog.DiscardHandler))
			if got.refused || got.signedIn || authn.calls.Load() != 0 {
				t.Fatalf("admit = %+v with %d token checks, want no refusal, no caller and no token check",
					got, authn.calls.Load())
			}
		})
	}

	t.Run("other path from the refused address", func(t *testing.T) {
		t.Parallel()

		authn := &countingAuthn{calls: atomic.Int32{}}
		caller := requestCaller{acceptsBasic: nil, jobRoutes: noJobRoutes(), authn: authn, allow: newTestGate(t, store)}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
		r.Header.Set("Authorization", "Bearer token")

		rec := httptest.NewRecorder()

		got := caller.admit(rec, r, refused, slog.New(slog.DiscardHandler))
		if !got.refused || rec.Code != http.StatusForbidden || authn.calls.Load() != 0 {
			t.Fatalf("admit = %+v, status %d, %d token checks, want a 403 and no token check",
				got, rec.Code, authn.calls.Load())
		}
	})

	t.Run("control: allowed address on another path", func(t *testing.T) {
		t.Parallel()

		authn := &countingAuthn{calls: atomic.Int32{}}
		caller := requestCaller{acceptsBasic: nil, jobRoutes: noJobRoutes(), authn: authn, allow: newTestGate(t, store)}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
		r.Header.Set("Authorization", "Bearer token")

		got := caller.admit(
			httptest.NewRecorder(),
			r,
			netip.MustParseAddr("198.51.100.5"),
			slog.New(slog.DiscardHandler),
		)
		if got.refused || !got.signedIn || authn.calls.Load() != 1 {
			t.Fatalf("admit = %+v with %d token checks, want a caller and one token check", got, authn.calls.Load())
		}
	})
}

// TestAdmitAnswersUnavailableForAStoppedDatabase is the handler-layer test of
// the outage: a credentialed request while the settings read fails with the
// sentinel gets the 503, no token is read, and no denial entry is written.
func TestAdmitAnswersUnavailableForAStoppedDatabase(t *testing.T) {
	t.Parallel()

	server := &recordingServer{mu: sync.Mutex{}, entries: nil}
	gate := newTestGate(t, &failingSettingsStore{
		Store: nil, values: nil, err: wrappedOutage(), failFrom: 1, calls: atomic.Int32{},
	})
	gate.audit = server

	authn := &countingAuthn{calls: atomic.Int32{}}
	caller := requestCaller{acceptsBasic: nil, jobRoutes: noJobRoutes(), authn: authn, allow: gate}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
	r.Header.Set("Authorization", "Bearer token")

	rec := httptest.NewRecorder()

	got := caller.admit(rec, r, netip.MustParseAddr("198.51.100.7"), slog.New(slog.DiscardHandler))
	if !got.refused || got.signedIn || rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("admit = %+v, status %d, want a refusal with a 503", got, rec.Code)
	}

	assertOutageAnswer(t, rec)

	if authn.calls.Load() != 0 {
		t.Fatalf("%d token checks during the outage, want none", authn.calls.Load())
	}

	server.mu.Lock()
	entries := len(server.entries)
	server.mu.Unlock()

	if entries != 0 {
		t.Fatalf("%d denial entries, want none", entries)
	}
}

// TestAllowlistRefusalWritesAuditEntry proves that a refusal writes its
// security entry: one refused address, one entry of the action
// installation:deny-ip-allowlist with the outcome denied. It fails when the
// record closure of the gate writes nothing.
func TestAllowlistRefusalWritesAuditEntry(t *testing.T) {
	t.Parallel()

	outside := netip.MustParseAddr("203.0.113.9")
	server := &recordingServer{mu: sync.Mutex{}, entries: nil}
	gate := newTestGate(
		t,
		&failingSettingsStore{Store: nil, err: nil, calls: atomic.Int32{}, failFrom: 1 << 20, values: map[string]string{
			ipallow.SettingEnabled: "true", ipallow.SettingInstallation: "198.51.100.0/24",
		}},
	)
	gate.audit = server

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
	r.Header.Set("Authorization", "Bearer token")

	checker := gate.checker(t.Context(), r)
	if checker == nil {
		t.Fatal("checker = nil, want a checker")
	}

	if decision := checker.check(t.Context(), outside); !decision.Denied {
		t.Fatalf("decision = %+v, want a denial", decision)
	}

	server.mu.Lock()
	defer server.mu.Unlock()

	if len(server.entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(server.entries))
	}

	got := server.entries[0]
	if got.Action != "installation:deny-ip-allowlist" || got.Outcome != audit.OutcomeDenied ||
		got.Kind != audit.KindSecurity || got.SourceIP != outside.String() {
		t.Fatalf("entry = %+v, want installation:deny-ip-allowlist, denied, security, %s", got, outside)
	}
}

// TestAllowlistRefusalAuditIsLimited is the hostile test of the audit bound: a
// client outside the list that sends many requests in one window writes one
// entry, a second address writes its own entry, and the next window carries
// the count of the held back refusals. The 403 decision is the same for each
// request, also when the limiter drops the entry. It fails when the limiter
// is removed from the record path.
func TestAllowlistRefusalAuditIsLimited(t *testing.T) {
	t.Parallel()

	const refusals = 50

	outside := netip.MustParseAddr("203.0.113.9")
	other := netip.MustParseAddr("203.0.113.10")
	server := &recordingServer{mu: sync.Mutex{}, entries: nil}

	var (
		clockMu sync.Mutex
		clock   = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	)

	now := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()

		return clock
	}

	gate := newTestGate(
		t,
		&failingSettingsStore{Store: nil, err: nil, calls: atomic.Int32{}, failFrom: 1 << 20, values: map[string]string{
			ipallow.SettingEnabled: "true", ipallow.SettingInstallation: "198.51.100.0/24",
		}},
	)
	gate.audit = server
	gate.now = now
	gate.limiter = denylimit.New(denylimit.Config{
		Window: time.Minute, MaxKeys: 100, MaxFlush: 100, MaxKeysPerPrincipal: 10, Now: now,
	})

	refuse := func(address netip.Addr) {
		t.Helper()

		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
		r.Header.Set("Authorization", "Bearer x")

		checker := gate.checker(t.Context(), r)
		if checker == nil {
			t.Fatal("checker = nil, want a checker")
		}

		if decision := checker.check(t.Context(), address); !decision.Denied {
			t.Fatalf("decision for %s = %+v, want a denial", address, decision)
		}
	}

	count := func() int {
		server.mu.Lock()
		defer server.mu.Unlock()

		return len(server.entries)
	}

	for range refusals {
		refuse(outside)
	}

	if got := count(); got != 1 {
		t.Fatalf("entries after %d refusals from one address = %d, want 1", refusals, got)
	}

	refuse(other)

	if got := count(); got != 2 {
		t.Fatalf("entries after a second address = %d, want 2", got)
	}

	clockMu.Lock()
	clock = clock.Add(2 * time.Minute)
	clockMu.Unlock()

	refuse(outside)

	server.mu.Lock()
	defer server.mu.Unlock()

	var carried bool

	for _, entry := range server.entries {
		if entry.SourceIP == outside.String() && strings.Contains(entry.Reason, "49 further refusals") {
			carried = true
		}
	}

	if !carried {
		t.Fatalf("no entry carries the count of 49 held back refusals: %+v", server.entries)
	}
}

var errAppendRefused = errors.New("append refused")

// failFirstServer is an audit.ServerStore that refuses its first append.
type failFirstServer struct {
	inner  recordingServer
	failed bool
}

// AppendServer implements audit.ServerStore.
func (s *failFirstServer) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	s.inner.mu.Lock()

	if !s.failed {
		s.failed = true
		s.inner.mu.Unlock()

		return audit.Entry{}, errAppendRefused
	}

	s.inner.mu.Unlock()

	return s.inner.AppendServer(ctx, e)
}

// limitedGate is a gate with a limiter, a recording audit store and a clock
// that a test moves.
type limitedGate struct {
	gate  allowlistRequestGate
	store *recordingServer
	clock *atomic.Int64
}

// newLimitedGate returns a gate for the installation list 198.51.100.0/24
// with a limiter of maxKeys keys and a window of one minute. store is the
// audit store of the gate; nil means a recording store.
func newLimitedGate(t *testing.T, maxKeys int, store audit.ServerStore) limitedGate {
	t.Helper()

	var clock atomic.Int64

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return start.Add(time.Duration(clock.Load())) }

	recorded := &recordingServer{mu: sync.Mutex{}, entries: nil}
	if store == nil {
		store = recorded
	}

	gate := newTestGate(
		t,
		&failingSettingsStore{Store: nil, err: nil, calls: atomic.Int32{}, failFrom: 1 << 20, values: map[string]string{
			ipallow.SettingEnabled: "true", ipallow.SettingInstallation: "198.51.100.0/24",
		}},
	)
	gate.audit = store
	gate.now = now
	gate.limiter = denylimit.New(denylimit.Config{
		Window: time.Minute, MaxKeys: maxKeys, MaxFlush: 100, MaxKeysPerPrincipal: 10, Now: now,
	})

	return limitedGate{gate: gate, store: recorded, clock: &clock}
}

// advance moves the clock of the gate.
func (l limitedGate) advance(d time.Duration) { l.clock.Add(int64(d)) }

// refuse sends one request from address and requires the denial.
func (l limitedGate) refuse(t *testing.T, address netip.Addr) {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
	r.Header.Set("Authorization", "Bearer x")

	checker := l.gate.checker(t.Context(), r)
	if checker == nil {
		t.Fatal("checker = nil, want a checker")
	}

	if decision := checker.check(t.Context(), address); !decision.Denied {
		t.Fatalf("decision for %s = %+v, want a denial", address, decision)
	}
}

// entries returns a copy of the recorded entries.
func (l limitedGate) entries() []audit.Entry {
	l.store.mu.Lock()
	defer l.store.mu.Unlock()

	return append([]audit.Entry(nil), l.store.entries...)
}

// hasEntry reports whether an entry has the source address and a reason that
// holds text.
func hasEntry(entries []audit.Entry, address netip.Addr, text string) bool {
	for i := range entries {
		if entries[i].SourceIP == address.String() && strings.Contains(entries[i].Reason, text) {
			return true
		}
	}

	return false
}

// TestAllowlistLimiterIgnoresForeignCounts is the hostile test of the label of
// a flush entry: the table holds the count of another adapter's key, for
// example the stack:delete denials of a principal. A refusal from an address
// that sweeps the table must not write that count as an allowlist entry. It
// fails when the flush filter is removed.
func TestAllowlistLimiterIgnoresForeignCounts(t *testing.T) {
	t.Parallel()

	g := newLimitedGate(t, 100, nil)
	foreign := denylimit.Key{Principal: "alice", Action: "stack:delete", Kind: "stack", Scope: "team"}

	g.gate.limiter.Allow(foreign)
	g.gate.limiter.Allow(foreign)
	g.advance(2 * time.Minute)

	g.refuse(t, netip.MustParseAddr("203.0.113.9"))

	entries := g.entries()
	if len(entries) != 1 {
		t.Fatalf("entries = %d (%+v), want 1: the count of the foreign key must not be written", len(entries), entries)
	}
}

// TestAllowlistFlushWritesHeldBackCounts is the test of the flush loop of a
// refusal: the count of an address whose window ended goes out with the next
// refusal of another address. It fails when the loop is removed.
func TestAllowlistFlushWritesHeldBackCounts(t *testing.T) {
	t.Parallel()

	g := newLimitedGate(t, 100, nil)
	first, second := netip.MustParseAddr("203.0.113.9"), netip.MustParseAddr("203.0.113.10")

	for range 3 {
		g.refuse(t, first)
	}

	g.advance(2 * time.Minute)
	g.refuse(t, second)

	if !hasEntry(g.entries(), first, "2 further refusals") {
		t.Fatalf("no flush entry for %s with the count 2: %+v", first, g.entries())
	}
}

// TestAllowlistFailedAppendKeepsTheCount is the test of the release of a
// failed append: the first entry cannot be stored, so the next refusal in the
// same window writes an entry that carries the lost refusal. It fails when
// the release is removed.
func TestAllowlistFailedAppendKeepsTheCount(t *testing.T) {
	t.Parallel()

	failing := &failFirstServer{inner: recordingServer{mu: sync.Mutex{}, entries: nil}, failed: false}
	g := newLimitedGate(t, 100, failing)
	address := netip.MustParseAddr("203.0.113.9")

	g.refuse(t, address)
	g.refuse(t, address)

	failing.inner.mu.Lock()
	defer failing.inner.mu.Unlock()

	if len(failing.inner.entries) != 1 || !strings.Contains(failing.inner.entries[0].Reason, "1 further refusals") {
		t.Fatalf("entries = %+v, want one entry that carries the count 1", failing.inner.entries)
	}
}

// TestAllowlistOverflowEntry is the test of the overflow label: a limiter
// with room for one key gives the second address the aggregate entry, which
// names untracked client addresses. It fails when the overflow case is
// removed.
func TestAllowlistOverflowEntry(t *testing.T) {
	t.Parallel()

	g := newLimitedGate(t, 1, nil)

	g.refuse(t, netip.MustParseAddr("203.0.113.9"))
	g.refuse(t, netip.MustParseAddr("203.0.113.10"))

	var found bool

	for _, entry := range g.entries() {
		if strings.Contains(entry.Object, "untracked client addresses") {
			found = true
		}
	}

	if !found {
		t.Fatalf("no overflow entry: %+v", g.entries())
	}
}

// TestAllowlistShutdownFlush is the test of the drain at shutdown: the count
// that the limiter holds is written once. It fails when the drain is removed.
func TestAllowlistShutdownFlush(t *testing.T) {
	t.Parallel()

	g := newLimitedGate(t, 100, nil)
	address := netip.MustParseAddr("203.0.113.9")

	for range 3 {
		g.refuse(t, address)
	}

	allowlistAudit{
		store: g.gate.audit, limiter: g.gate.limiter, now: g.gate.now, logger: g.gate.logger,
	}.flush(t.Context())

	if !hasEntry(g.entries(), address, "2 further refusals") {
		t.Fatalf("no shutdown entry with the count 2: %+v", g.entries())
	}
}

// TestAllowlistLimiterIsNotShared fails when the gate shares the limiter of
// the other adapters: many client addresses would then fill its table before
// sign-in and push the denials of signed-in principals into the overflow count.
func TestAllowlistLimiterIsNotShared(t *testing.T) {
	t.Parallel()

	cfg := defaultSettings()
	if cfg.allowlistLimiter == nil || cfg.allowlistLimiter == cfg.denialLimiter {
		t.Fatal("the allowlist limiter is nil or the shared denial limiter")
	}
}

// recordingFlush records that the shared flush ran.
type recordingFlush struct{ ran atomic.Bool }

// Flush implements denialFlush.
func (f *recordingFlush) Flush(context.Context) { f.ran.Store(true) }

// TestJoinFlushersDrainsBoth tests the function that the server calls at
// shutdown: it runs the shared flush and writes the counts of the allowlist
// gate. It fails when either call is removed.
func TestJoinFlushersDrainsBoth(t *testing.T) {
	t.Parallel()

	g := newLimitedGate(t, 100, nil)
	address := netip.MustParseAddr("203.0.113.9")

	for range 3 {
		g.refuse(t, address)
	}

	shared := &recordingFlush{ran: atomic.Bool{}}
	flush := joinFlushers(shared, allowlistAudit{
		store: g.gate.audit, limiter: g.gate.limiter, now: g.gate.now, logger: g.gate.logger,
	})

	flush(t.Context())

	if !shared.ran.Load() {
		t.Fatal("the shared flush did not run")
	}

	if !hasEntry(g.entries(), address, "2 further refusals") {
		t.Fatalf("no allowlist count at shutdown: %+v", g.entries())
	}
}

// TestAllowlistGateUsesItsOwnLimiter sends refusals through the gate that the
// server builds and checks that the shared denial limiter stays empty. It
// fails when the gate takes the shared limiter.
func TestAllowlistGateUsesItsOwnLimiter(t *testing.T) {
	t.Parallel()

	cfg := defaultSettings()
	server := &recordingServer{mu: sync.Mutex{}, entries: nil}
	gate := allowlistGateOf(cfg, server)

	if gate.limiter != cfg.allowlistLimiter {
		t.Fatal("the gate does not use the allowlist limiter of the settings")
	}

	gate.settings = newTestGate(
		t,
		&failingSettingsStore{Store: nil, err: nil, calls: atomic.Int32{}, failFrom: 1 << 20, values: map[string]string{
			ipallow.SettingEnabled: "true", ipallow.SettingInstallation: "198.51.100.0/24",
		}},
	).settings

	for _, address := range []string{"203.0.113.9", "203.0.113.10", "203.0.113.11"} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
		r.Header.Set("Authorization", "Bearer x")

		checker := gate.checker(t.Context(), r)
		if checker == nil {
			t.Fatal("checker = nil, want a checker")
		}

		if decision := checker.check(t.Context(), netip.MustParseAddr(address)); !decision.Denied {
			t.Fatalf("decision for %s = %+v, want a denial", address, decision)
		}
	}

	if got := cfg.denialLimiter.Len(); got != 0 {
		t.Fatalf("the shared denial limiter holds %d keys, want 0", got)
	}

	if got := cfg.allowlistLimiter.Len(); got != 3 {
		t.Fatalf("the allowlist limiter holds %d keys, want 3", got)
	}
}

// TestAllowlistGateAnswersUnavailableForAStoppedDatabase checks that a read of
// the allowlist setting that fails because the database does not answer is
// denied with a 503 and no denial entry, and that any other failed read keeps
// the 403. It fails when the gate turns a stopped database into a refusal of
// the client address.
func TestAllowlistGateAnswersUnavailableForAStoppedDatabase(t *testing.T) {
	t.Parallel()

	inside := netip.MustParseAddr("198.51.100.7")
	values := map[string]string{ipallow.SettingEnabled: "true", ipallow.SettingInstallation: "198.51.100.0/24"}

	tests := []struct {
		name       string
		err        error
		failFrom   int32
		wantStatus int
		wantEntry  bool
	}{
		{"enabled read: database down", namespace.ErrUnavailable, 1, http.StatusServiceUnavailable, false},
		{"list read: database down", namespace.ErrUnavailable, 2, http.StatusServiceUnavailable, false},
		// The production chain: the settings service wraps the error of the
		// store adapter, and the adapter error holds the sentinel in its
		// Unwrap() []error list. A match of one level only fails these rows.
		{"enabled read: wrapped chain", wrappedOutage(), 1, http.StatusServiceUnavailable, false},
		{"list read: wrapped chain", wrappedOutage(), 2, http.StatusServiceUnavailable, false},
		// These rows show that no string match is used: errStoreDown has the
		// same text as the sentinel, and it still gets the 403.
		{"enabled read: other failure", errStoreDown, 1, http.StatusForbidden, true},
		{"list read: other failure", errStoreDown, 2, http.StatusForbidden, true},
		// Hostile row: it looks like an outage, but it does not wrap the
		// sentinel, so it is a refusal.
		{"enabled read: outage text without the sentinel", lookalikeOutage(), 1, http.StatusForbidden, true},
		{"list read: outage text without the sentinel", lookalikeOutage(), 2, http.StatusForbidden, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			server := &recordingServer{mu: sync.Mutex{}, entries: nil}
			gate := newTestGate(t, &failingSettingsStore{
				Store: nil, values: values, failFrom: tc.failFrom, err: tc.err, calls: atomic.Int32{},
			})
			gate.audit = server

			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
			r.Header.Set("Authorization", "Bearer token")

			decision := gate.checker(t.Context(), r).check(t.Context(), inside)
			if !decision.Denied {
				t.Fatalf("decision = %+v, want a denial", decision)
			}

			rec := httptest.NewRecorder()
			writeAllowlistDenial(t.Context(), rec, slog.New(slog.DiscardHandler), decision)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.wantStatus, rec.Body.String())
			}

			if tc.wantStatus == http.StatusServiceUnavailable {
				assertOutageAnswer(t, rec)
			} else {
				assertRefusalAnswer(t, rec)
			}

			server.mu.Lock()
			got := len(server.entries) > 0
			server.mu.Unlock()

			if got != tc.wantEntry {
				t.Fatalf("denial entry written = %t, want %t", got, tc.wantEntry)
			}
		})
	}
}

// wrappedOutage returns the error that a stopped database gives in
// production: the adapter wraps the sentinel and the driver error with Join,
// and the settings read wraps that again.
func wrappedOutage() error {
	return fmt.Errorf("read settings: %w",
		fmt.Errorf("select settings: %w", errors.Join(namespace.ErrUnavailable, errDriver)))
}

// lookalikeOutage returns an error with the text of the outage that does not
// wrap the sentinel.
func lookalikeOutage() error {
	return fmt.Errorf("x: %w", errors.Join(errStoreDown, errOutageLikeTxt))
}

// assertRefusalAnswer checks the answer of a refusal: the code of a refusal
// and no Retry-After.
func assertRefusalAnswer(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	retry := rec.Header().Get("Retry-After")
	body := rec.Body.String()

	if retry != "" || !strings.Contains(body, errcode.AccessIPNotAllowed) {
		t.Fatalf("refusal: Retry-After %q, body %s, want no Retry-After and %s",
			retry, body, errcode.AccessIPNotAllowed)
	}
}

// assertOutageAnswer checks the answer of an outage: the Retry-After header
// and the code namespace.unavailable, and never the code of a refusal.
func assertOutageAnswer(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	retry := rec.Header().Get("Retry-After")
	body := rec.Body.String()

	want := strconv.FormatInt(problem.RetryAfterSeconds(problem.StoreRetryAfter), 10)
	if retry != want {
		t.Fatalf("Retry-After = %q, want %q", retry, want)
	}

	if !strings.Contains(body, errcode.NamespaceUnavailable) || strings.Contains(body, "ip-not-allowed") {
		t.Fatalf("body = %s, want the code %s and no ip-not-allowed", body, errcode.NamespaceUnavailable)
	}
}

// TestAdmitCarriesOnlyASuccessfulSwitchRead proves that admit puts the value of
// the switch in the context of the request only when the read succeeded. A
// failed read must never become an "off" value that the gate trusts. It fails
// when admit stores a value after a failed read.
func TestAdmitCarriesOnlyASuccessfulSwitchRead(t *testing.T) {
	t.Parallel()

	addr := netip.MustParseAddr("198.51.100.7")

	t.Run("failed read carries nothing", func(t *testing.T) {
		t.Parallel()

		gate := newTestGate(t, &failingSettingsStore{
			Store: nil, values: nil, err: wrappedOutage(), failFrom: 1, calls: atomic.Int32{},
		})
		caller := requestCaller{
			acceptsBasic: nil,
			jobRoutes:    noJobRoutes(),
			authn:        &countingAuthn{calls: atomic.Int32{}},
			allow:        gate,
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
		r.Header.Set("Authorization", "Bearer token")

		// Defense in depth: admit refuses the request after a failed read, and
		// the checker also marks no read. Each layer is checked alone.
		if checker := gate.checker(r.Context(), r); checker == nil || checker.switchRead {
			t.Fatal("the checker marked a failed switch read as a read, want no read")
		}

		got := caller.admit(httptest.NewRecorder(), r, addr, slog.New(slog.DiscardHandler))
		if got.switchRead {
			t.Fatal("admit carried a switch value after a failed read, want none")
		}
	})

	t.Run("successful read carries the value", func(t *testing.T) {
		t.Parallel()

		gate := newTestGate(t, &failingSettingsStore{
			Store: nil, err: nil, calls: atomic.Int32{}, failFrom: 1 << 20,
			values: map[string]string{ipallow.SettingEnabled: "false"},
		})
		caller := requestCaller{
			acceptsBasic: nil,
			jobRoutes:    noJobRoutes(),
			authn:        &countingAuthn{calls: atomic.Int32{}},
			allow:        gate,
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
		r.Header.Set("Authorization", "Bearer token")

		got := caller.admit(httptest.NewRecorder(), r, addr, slog.New(slog.DiscardHandler))
		if !got.switchRead || got.switchOn {
			t.Fatal("admit carried no switch value after a successful read, want one")
		}
	})
}

// TestWithSwitchStoresOnlyARead proves that a request whose admit did not read
// the switch gets no value in its context, so that the gate reads the switch
// itself and a failed read denies. It fails when withSwitch stores a value
// without a successful read, because the gate then trusts "off".
func TestWithSwitchStoresOnlyARead(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)

	var none identity.Principal

	unread := admission{
		caller: none, signedIn: false, refused: false, switchRead: false, switchOn: false,
	}
	if _, ok := allowlistswitch.From(unread.withSwitch(r).Context()); ok {
		t.Fatal("withSwitch stored a switch value with no read, want none")
	}

	read := admission{
		caller: none, signedIn: false, refused: false, switchRead: true, switchOn: true,
	}
	if v, ok := allowlistswitch.From(read.withSwitch(r).Context()); !ok || !v.On {
		t.Fatalf("withSwitch after a read of on = %+v, %v, want on and stored", v, ok)
	}
}
