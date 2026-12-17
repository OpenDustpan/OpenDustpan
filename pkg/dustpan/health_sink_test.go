package dustpan_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/logsink/file"
	"opendustpan.org/opendustpan/pkg/setting"
)

// sinkClockStore keeps real SQL cursors and controls only database time.
type sinkClockStore struct {
	*sqlite.Store

	now    atomic.Pointer[time.Time]
	fail   atomic.Bool
	cancel atomic.Pointer[context.CancelFunc]
}

var errProbeClock = errors.New("private-clock-failure")

func (s *sinkClockStore) DatabaseNow(ctx context.Context) (time.Time, error) {
	if cancel := s.cancel.Swap(nil); cancel != nil {
		(*cancel)()
	}
	if s.fail.Load() {
		return time.Time{}, errProbeClock
	}
	if at := s.now.Load(); at != nil {
		return *at, nil
	}
	return s.Store.DatabaseNow(ctx)
}

func newSinkProbeHandler(t *testing.T, st *sinkClockStore, name string) http.Handler {
	t.Helper()
	sink, err := file.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := sink.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})

	opts := append(auditSinkServerOptions(t, st.Store), dustpan.WithNamespaceStore(st),
		dustpan.WithAuditSinks(audit.ShipSink{Sink: sink, Name: name, Kind: "file", Interval: 0}))
	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := srv.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	return startedHandler(t, srv)
}

func TestReadinessReflectsSinkLag(t *testing.T) {
	t.Parallel()
	st := new(sinkClockStore)
	st.Store = openAuditStore(t)
	const name = "private-sink"
	handler := newSinkProbeHandler(t, st, name)
	entries, err := st.After(t.Context(), audit.ServerScope, 0, 100)
	if err != nil || len(entries) == 0 {
		t.Fatalf("installation entries: %d, %v", len(entries), err)
	}

	check := func(age time.Duration, want int) {
		t.Helper()
		now := entries[0].At.Add(age)
		st.now.Store(&now)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/health/ready/api", http.NoBody)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != want ||
			(want == http.StatusServiceUnavailable && !strings.Contains(body, `"failed":["sink-lag"]`)) {
			t.Fatalf("age %v: got %d %s, want %d", age, rec.Code, body, want)
		}
		if strings.Contains(body, name) || strings.Contains(body, errProbeClock.Error()) {
			t.Fatal("probe exposed sink details")
		}
	}

	// A caller that disconnects during a read must not start a hold
	// for the next probe.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	st.cancel.Store(&cancel)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/health/ready/api", http.NoBody)
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if ctx.Err() == nil {
		t.Fatal("probe never sampled the database clock")
	}

	check(300*time.Second, http.StatusOK)
	check(301*time.Second, http.StatusServiceUnavailable)
	checkSinkLimit(t, handler)

	// Another worker advances the shared cursor without notifying this API.
	claim, err := st.AcquireSinkLease(t.Context(), name, "other-worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	err = st.AdvanceSinkCursor(
		t.Context(),
		audit.ServerFence(),
		claim,
		name,
		entries[len(entries)-1].Sequence,
	)
	if err != nil {
		t.Fatal(err)
	}
	check(302*time.Second, http.StatusServiceUnavailable)
	check(331*time.Second, http.StatusServiceUnavailable)
	st.fail.Store(true)
	check(332*time.Second, http.StatusServiceUnavailable)
	st.fail.Store(false)
	check(333*time.Second, http.StatusServiceUnavailable)
	check(362*time.Second, http.StatusServiceUnavailable)
	check(363*time.Second, http.StatusOK)
}

func checkSinkCapabilities(t *testing.T, handler http.Handler, want string) {
	t.Helper()
	for _, signedIn := range []bool{false, true} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/capabilities", http.NoBody)
		if signedIn {
			req.Header.Set("Authorization", "Bearer "+adminToken)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || w.Code != http.StatusOK {
			t.Fatalf("capabilities = %d %s: %v", w.Code, w.Body, err)
		}
		limit := string(doc["auditSinkMaxLagSeconds"])
		if (signedIn && limit != want) || (!signedIn && limit != "") {
			t.Fatalf("signed in %t, capabilities = %s", signedIn, w.Body)
		}
	}
}

func checkSinkLimit(t *testing.T, handler http.Handler) {
	t.Helper()
	checkSinkCapabilities(t, handler, "300")
	ts := httptest.NewServer(handler)
	defer ts.Close()
	doc, _ := readSettings(t, ts.URL)
	item := itemOf(t, doc, "audit-sink-max-lag-seconds")
	if item.Value != float64(300) || item.DatabaseLayer {
		t.Fatalf("want fixed 300 second limit, got %+v", item)
	}
}

func TestSinkLimitAbsentWithoutSinks(t *testing.T) {
	t.Parallel()
	srv := newAuditSinkServer(t, openAuditStore(t))
	defer func() {
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
	}()
	handler := startedHandler(t, srv)
	checkSinkCapabilities(t, handler, "")
	ts := httptest.NewServer(handler)
	defer ts.Close()
	doc, _ := readSettings(t, ts.URL)
	for _, item := range doc.Settings {
		if item.Key == "audit-sink-max-lag-seconds" {
			t.Fatal("limit advertised without a sink")
		}
	}
}

type staticSinkLimit struct{}

func (staticSinkLimit) Lookup(key string) (setting.StaticValue, bool) {
	return setting.StaticValue{Source: setting.SourceFile, Value: "1", By: key}, key == "audit-sink-max-lag-seconds"
}

func TestSinkLimitRefusesStaticOverride(t *testing.T) {
	t.Parallel()
	st := openAuditStore(t)
	sink, err := file.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := sink.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	opts := append(auditSinkServerOptions(t, st),
		dustpan.WithSettings(st.SettingStore(), nil, staticSinkLimit{}),
		dustpan.WithAuditSinks(audit.ShipSink{Sink: sink, Name: "test", Kind: "file", Interval: 0}))
	srv, err := dustpan.NewServer(opts...)
	if err == nil {
		t.Error("accepted a static override")
		if closeErr := srv.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		return
	}
	if !errors.Is(err, dustpan.ErrInvalidOption) || !strings.Contains(err.Error(), "audit-sink-max-lag-seconds") {
		t.Fatalf("unexpected error: %v", err)
	}
}
