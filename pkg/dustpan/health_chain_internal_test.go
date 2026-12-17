package dustpan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// errChainCanary is the read failure of the chain store in the tests.
var errChainCanary = errors.New("chain-canary\r\nlevel=ERROR msg=forged")

// fixedChainStore answers ChainRecord with record and err, and ignores the
// context, as a store adapter can do.
type fixedChainStore struct {
	audit.ChainStore

	mu     sync.Mutex
	record audit.ChainRecord
	err    error
}

func (s *fixedChainStore) ChainRecord(context.Context) (audit.ChainRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.record, s.err
}

func (s *fixedChainStore) set(state audit.ChainState, pending bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.record.State, s.record.Pending, s.err = state, pending, err
}

// newProbeChain returns a chain with the setting on that reads store and logs
// to logger.
func newProbeChain(t *testing.T, store audit.ChainStore, logger *slog.Logger) *auditChain {
	t.Helper()

	chain := newTestAuditChain(t, audit.ChainOn)
	chain.store = store
	chain.logger = logger

	return chain
}

// TestReadinessStateHostileRecords sends each hostile record straight to
// readinessState, as if the store, the schema and the probe handler all
// failed to stop it.
func TestReadinessStateHostileRecords(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name       string
		expired    bool
		state      audit.ChainState
		pending    bool
		err        error
		wantState  string
		wantReason string
	}{
		{"error with a valid record", false, audit.ChainStateOn, false, errChainCanary, "", chainReasonReadFailed},
		{"expired context with a valid record", true, audit.ChainStateOn, false, nil, "", chainReasonDeadline},
		{"empty state", false, "", true, nil, "", chainReasonUnknownState},
		{"upper case state", false, "ON", true, nil, "", chainReasonUnknownState},
		{"state with CR and LF", false, "on\r\n", true, nil, "", chainReasonUnknownState},
		{"invalid state", false, "invalid", true, nil, "", chainReasonUnknownState},
		{"mismatch with pending", false, audit.ChainStateOff, true, nil, chainWaits, ""},
		{"mismatch without pending", false, audit.ChainStateOff, false, nil, "", chainReasonMismatch},
		{"match", false, audit.ChainStateOn, false, nil, chainAdmits, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			store := new(fixedChainStore)
			store.set(row.state, row.pending, row.err)
			chain := newProbeChain(t, store, slog.New(slog.DiscardHandler))

			ctx := t.Context()
			if row.expired {
				expired, cancel := context.WithCancel(ctx)
				cancel()
				ctx = expired
			}

			got := chain.readinessState(ctx)
			if got.state != row.wantState || got.reason != row.wantReason {
				t.Errorf("readinessState = %q, %q, want %q, %q", got.state, got.reason, row.wantState, row.wantReason)
			}
		})
	}
}

// TestChainInfoFailsClosed sends each state straight to chainInfo, as if
// readinessState returned a value outside its rule.
func TestChainInfoFailsClosed(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		state string
		ok    bool
	}{
		{chainAdmits, true},
		{chainWaits, true},
		{"", false},
		{"ADMITS", false},
		{chainAdmits + "\n", false},
		{chainReasonMismatch, false},
		{"unknown", false},
	} {
		t.Run(row.state, func(t *testing.T) {
			t.Parallel()

			info, ok := chainInfo(row.state)
			if ok != row.ok {
				t.Fatalf("chainInfo(%q) ok = %t, want %t", row.state, ok, row.ok)
			}
			if !ok && info != nil {
				t.Errorf("chainInfo(%q) info = %v, want nil", row.state, info)
			}
		})
	}
}

// TestReadinessStateLogsReasonChanges reads the log entries of a sequence of
// probes. Each change of the reason writes one entry, a repeated reason writes
// none, and no value of an entry holds CR or LF.
func TestReadinessStateLogsReasonChanges(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	store := new(fixedChainStore)
	chain := newProbeChain(t, store, slog.New(slog.NewJSONHandler(&buf, nil)))

	for _, step := range []struct {
		state   audit.ChainState
		pending bool
		err     error
	}{
		{audit.ChainStateOn, false, errChainCanary},
		{audit.ChainStateOn, false, errChainCanary},
		{"on\r\nlevel=ERROR msg=forged", true, nil},
		{audit.ChainStateOff, false, nil},
		{audit.ChainStateOff, false, nil},
		{audit.ChainStateOn, false, nil},
		{audit.ChainStateOn, false, nil},
	} {
		store.set(step.state, step.pending, step.err)
		chain.readinessState(t.Context())
	}

	want := []struct{ level, reason string }{
		{"WARN", chainReasonReadFailed},
		{"WARN", chainReasonUnknownState},
		{"WARN", chainReasonMismatch},
		{"INFO", ""},
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != len(want) {
		t.Fatalf("got %d log entries, want %d:\n%s", len(lines), len(want), buf.String())
	}

	for i, line := range lines {
		checkProbeEntry(t, line, want[i].level, want[i].reason)
	}

	if !strings.Contains(lines[0], "chain-canary") || !strings.Contains(lines[2], `"stored_state":"off"`) {
		t.Errorf("entries do not name the error and the stored state:\n%s", buf.String())
	}
}

// checkProbeEntry checks that the JSON log entry line has level and reason,
// names the chain gate check, and holds no CR or LF in a value.
func checkProbeEntry(t *testing.T, line, level, reason string) {
	t.Helper()

	var entry map[string]any
	if err := json.Unmarshal([]byte(line), &entry); err != nil {
		t.Fatalf("decode %s: %v", line, err)
	}

	got := ""
	if text, ok := entry["reason"].(string); ok {
		got = text
	}

	if entry["level"] != level || got != reason || entry["check"] != checkChainGate {
		t.Errorf("entry %s, want level %s and reason %q", line, level, reason)
	}

	for key, value := range entry {
		if text, ok := value.(string); ok && strings.ContainsAny(text, "\r\n") {
			t.Errorf("entry %s: %s holds CR or LF: %q", line, key, text)
		}
	}
}

// TestChainProbeBoundsStoredState exercises the log boundary with a
// corrupt state from an adapter that does not enforce the SQL constraint.
func TestChainProbeBoundsStoredState(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	store := new(fixedChainStore)
	chain := newProbeChain(t, store, slog.New(slog.NewJSONHandler(&buf, nil)))
	store.set(audit.ChainState(strings.Repeat("x", 65)+"private-suffix"), false, nil)
	if got := chain.readinessState(t.Context()); got.reason != chainReasonUnknownState {
		t.Fatalf("reason = %q", got.reason)
	}

	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	stored, ok := entry["stored_state"].(string)
	if !ok || stored == "" || len(stored) > 64 || strings.Contains(stored, "private-suffix") {
		t.Fatalf("unexpected stored state of %d bytes in log", len(stored))
	}
}
