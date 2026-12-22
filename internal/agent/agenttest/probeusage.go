package agenttest

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
)

// UsageHarness reads committed rows independently of the probe store.
type UsageHarness struct {
	Stores ProbeHarness

	Rows func() []agent.ProbeUsage
	Exec func(string)
}

func usageSample(id agent.ProbeRef) agent.ProbeUsage {
	return agent.ProbeUsage{
		Probe: id, Check: "tools", Attempt: 1, Model: "vendor/model:v2",
		ProviderRequestID: "req-1.A_b:2", At: probeClock(),
		Usage: agent.Usage{InputTokens: 11, OutputTokens: 12, CacheReadTokens: 13, CacheWriteTokens: 14},
	}
}

// ProbeUsageSuite checks each field across the database boundary.
func ProbeUsageSuite(t *testing.T, h UsageHarness) {
	t.Helper()
	ctx := t.Context()
	id, err := h.Stores.First.Start(ctx, putProbe(t, h.Stores.Connections, "probe-A", "original"))
	if err != nil {
		t.Fatal("start pending")
	}
	other, err := h.Stores.Second.Start(ctx, agent.ProbeInput{Pending: nil, IfMatch: 0})
	if err != nil {
		t.Fatal("start inline")
	}
	rec := usageSample(id)
	invalidProbeUsage(t, h, rec)
	probeUsageReadFailure(t, h, rec)
	concurrentUsage(t, h, rec)
	distinctUsage(t, h, rec, other)
}

func concurrentUsage(t *testing.T, h UsageHarness, rec agent.ProbeUsage) {
	t.Helper()
	ctx := t.Context()
	done := make(chan error, 8)
	for i := range cap(done) {
		p := []agent.Probes{h.Stores.First, h.Stores.Second}[i%2]
		go func() { done <- p.RecordProbeUsage(ctx, rec) }()
	}
	for range cap(done) {
		if <-done != nil {
			t.Error("concurrent insert failed")
		}
	}
	retry := rec
	retry.Model = "replacement"
	retry.Usage.InputTokens++
	retry.ProviderRequestID = "second"
	retry.At = retry.At.Add(time.Millisecond)
	if h.Stores.Second.RecordProbeUsage(ctx, retry) != nil || !slices.Equal(h.Rows(), []agent.ProbeUsage{rec}) {
		t.Fatal("retry changed the first row")
	}
}

func distinctUsage(t *testing.T, h UsageHarness, rec agent.ProbeUsage, other agent.ProbeRef) {
	t.Helper()
	ctx, id := t.Context(), rec.Probe
	if h.Stores.First.Cancel(ctx, id) != nil {
		t.Fatal("cancel")
	}
	second, check, inline := rec, rec, rec
	second.Attempt = 2
	check.Check = "auth"
	check.ProviderRequestID = ""
	check.Usage = agent.Usage{InputTokens: 0, OutputTokens: 0, CacheReadTokens: 0, CacheWriteTokens: 0}
	inline.Probe = other
	want := []agent.ProbeUsage{rec, second, check, inline}
	for i := 1; i < len(want); i++ {
		if h.Stores.Second.RecordProbeUsage(ctx, want[i]) != nil {
			t.Fatal("distinct attempt refused")
		}
	}
	rows := h.Rows()
	if len(rows) != len(want) {
		t.Fatal("wrong ledger size")
	}
	for i := range want {
		if !slices.Contains(rows, want[i]) {
			t.Fatal("wrong ledger attribution")
		}
	}
	wantProbe(t, h.Stores.First, id, agent.CheckCanceled)
	h.Exec("DELETE FROM agent_probes")
	refuseStart(t, h.Stores.First, putProbe(t, h.Stores.Connections, id, "replacement"), agent.ErrProbeStale)
	if len(h.Rows()) != len(want) {
		t.Fatal("lost historical usage")
	}
}

func invalidProbeUsage(t *testing.T, h UsageHarness, rec agent.ProbeUsage) {
	t.Helper()
	for name, change := range map[string]func(*agent.ProbeUsage){
		"id":            func(r *agent.ProbeUsage) { r.Probe = "../canary" },
		"unknown":       func(r *agent.ProbeUsage) { r.Check = "canary" },
		"no call":       func(r *agent.ProbeUsage) { r.Check = "reach" },
		"zero":          func(r *agent.ProbeUsage) { r.Attempt = 0 },
		"third":         func(r *agent.ProbeUsage) { r.Attempt = 3 },
		"extra":         func(r *agent.ProbeUsage) { r.Check = "auth"; r.Attempt = 2 },
		"missing model": func(r *agent.ProbeUsage) { r.Model = " " },
		"hidden":        func(r *agent.ProbeUsage) { r.Model = "hidden\u200bcanary" },
		"control":       func(r *agent.ProbeUsage) { r.Model = "canary\n" },
		"encoding":      func(r *agent.ProbeUsage) { r.Model = "\xff" },
		"long model":    func(r *agent.ProbeUsage) { r.Model = strings.Repeat("x", 1025) },
		"request":       func(r *agent.ProbeUsage) { r.ProviderRequestID = "canary/1" },
		"long request":  func(r *agent.ProbeUsage) { r.ProviderRequestID = strings.Repeat("a", 129) },
		"input":         func(r *agent.ProbeUsage) { r.Usage.InputTokens = -1 },
		"output":        func(r *agent.ProbeUsage) { r.Usage.OutputTokens = -1 },
		"read":          func(r *agent.ProbeUsage) { r.Usage.CacheReadTokens = -1 },
		"write":         func(r *agent.ProbeUsage) { r.Usage.CacheWriteTokens = -1 },
		"overflow":      func(r *agent.ProbeUsage) { r.Usage.InputTokens = math.MaxInt64 },
		"before start":  func(r *agent.ProbeUsage) { r.At = r.At.Add(-time.Millisecond) },
		"time":          func(r *agent.ProbeUsage) { r.At = time.Time{} },
	} {
		bad := rec
		change(&bad)
		if !usageRefusal(h.Stores.First.RecordProbeUsage(t.Context(), bad), agent.ErrInvalid) || len(h.Rows()) != 0 {
			t.Fatalf("invalid usage: %s", name)
		}
	}
	rec.Probe = "missing"
	if !usageRefusal(h.Stores.First.RecordProbeUsage(t.Context(), rec), agent.ErrProbeNotFound) || len(h.Rows()) != 0 {
		t.Fatal("unknown probe")
	}
}

// ProbeUsageQuery selects all columns in the same order on both stores.
const ProbeUsageQuery = `SELECT probe_id, check_name, attempt, origin, model, provider_request_id,
 input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, recorded_at_ms FROM agent_probe_usage`

// UsageRows reads the ledger independently of the write path.
type UsageRows interface {
	Next() bool
	Scan(dest ...any) error
}

// ScanProbeUsage checks the origin and returns every row, including duplicates.
func ScanProbeUsage(t *testing.T, rows UsageRows) []agent.ProbeUsage {
	t.Helper()
	var result []agent.ProbeUsage
	for rows.Next() {
		var r agent.ProbeUsage
		var origin, id, check string
		var ms int64
		err := rows.Scan(
			&id,
			&check,
			&r.Attempt,
			&origin,
			&r.Model,
			&r.ProviderRequestID,
			&r.Usage.InputTokens,
			&r.Usage.OutputTokens,
			&r.Usage.CacheReadTokens,
			&r.Usage.CacheWriteTokens,
			&ms,
		)
		if err != nil || origin != "probe" {
			t.Fatal("invalid probe usage row")
		}
		r.Probe = agent.ProbeRef(id)
		r.Check = agent.CheckName(check)
		r.At = time.UnixMilli(ms)
		result = append(result, r)
	}

	return result
}

// ProbeUsageRollback starts with a trigger that fails after an insert.
func ProbeUsageRollback(t *testing.T, h UsageHarness) {
	t.Helper()
	ctx := t.Context()
	id, err := h.Stores.First.Start(ctx, agent.ProbeInput{Pending: nil, IfMatch: 0})
	if err != nil {
		t.Fatal("start probe")
	}
	rec := usageSample(id)
	if !usageRefusal(h.Stores.First.RecordProbeUsage(ctx, rec), agent.ErrProbeStore) || len(h.Rows()) != 0 {
		t.Fatal("insert failure")
	}
	wantProbe(t, h.Stores.Second, id, agent.CheckPending)
}

func probeUsageReadFailure(t *testing.T, h UsageHarness, rec agent.ProbeUsage) {
	t.Helper()
	ctx := t.Context()
	h.Exec("ALTER TABLE agent_probes RENAME TO unavailable_probes")
	bad := rec
	bad.ProviderRequestID = "canary/"
	if !usageRefusal(h.Stores.Second.RecordProbeUsage(ctx, bad), agent.ErrInvalid) {
		t.Fatal("read before validation")
	}
	if !usageRefusal(h.Stores.Second.RecordProbeUsage(ctx, rec), agent.ErrProbeStore) || len(h.Rows()) != 0 {
		t.Fatal("read failure")
	}
	h.Exec("ALTER TABLE unavailable_probes RENAME TO agent_probes")
	wantProbe(t, h.Stores.Second, rec.Probe, agent.CheckPending)
	h.Exec("ALTER TABLE agent_probe_usage RENAME TO unavailable_usage")
	refuseStart(t, h.Stores.Second, agent.ProbeInput{Pending: nil, IfMatch: 0}, agent.ErrProbeStore)
	h.Exec("ALTER TABLE unavailable_usage RENAME TO agent_probe_usage")
}

func usageRefusal(err, want error) bool {
	return errors.Is(err, want) && err.Error() == want.Error()
}
