package agenttest

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/audit"
)

// ProbeStores opens two adapters on one installation.
type ProbeStores func(t *testing.T, now func() time.Time) ProbeHarness

// ProbeHarness shares the connection database between two probe adapters.
type ProbeHarness struct {
	First       agent.Probes
	Second      agent.Probes
	Connections agent.ConnectionStore
}

// ProbesSuite checks the persistence of probe starts and cancellations.
func ProbesSuite(t *testing.T, open ProbeStores) {
	t.Helper()
	t.Run("RateLimitTwoInstances", func(t *testing.T) {
		t.Parallel()
		probeRateLimitTwoInstances(t, open)
	})
	t.Run("Pending", func(t *testing.T) {
		t.Parallel()
		probePending(t, open)
	})
	t.Run("Stale", func(t *testing.T) {
		t.Parallel()
		probeStale(t, open)
	})
	t.Run("Disconnect", func(t *testing.T) { t.Parallel(); probeDisconnect(t, open) })
	t.Run("Invalid", func(t *testing.T) { t.Parallel(); probeInvalid(t, open) })
	t.Run("Window", func(t *testing.T) { t.Parallel(); probeWindow(t, open) })
	t.Run("Current", func(t *testing.T) { t.Parallel(); probeCurrent(t, open) })
}

// probeCurrent checks the If-Match version against a current connection.
func probeCurrent(t *testing.T, open ProbeStores) {
	t.Helper()
	h := open(t, probeClock)
	a, c := h.First, h.Connections
	putProbe(t, c, "probe-A", "original")
	if err := c.Promote(t.Context(), "probe-A", probeEntry()); err != nil {
		t.Fatal("promote")
	}
	in := putProbe(t, c, "probe-B", "replacement")
	for _, ifMatch := range []int64{0, 2} {
		in.IfMatch = ifMatch
		refuseStart(t, a, in, agent.ErrProbeStale)
	}
	in.IfMatch = 1
	if id, err := a.Start(t.Context(), in); err != nil || id != "probe-B" {
		t.Fatal("start against the current version")
	}
}

// ProbeRowsHarness opens one store whose rows a test can change directly.
// Exec runs one statement and bypasses the check constraints of the table.
type ProbeRowsHarness struct {
	Probes      agent.Probes
	Connections agent.ConnectionStore
	Exec        func(t *testing.T, statement string)
}

// ProbeStoredRows checks that the adapter refuses stored rows that the
// schema and the adapter writes cannot make. Each case opens a new store.
func ProbeStoredRows(t *testing.T, open func(t *testing.T) ProbeRowsHarness) {
	t.Helper()
	t.Run("CurrentVersion", func(t *testing.T) {
		t.Parallel()
		h := open(t)
		putProbe(t, h.Connections, "probe-A", "original")
		if err := h.Connections.Promote(t.Context(), "probe-A", probeEntry()); err != nil {
			t.Fatal("promote")
		}
		h.Exec(t, "UPDATE agent_connection_current SET version = 2")
		in := putProbe(t, h.Connections, "probe-B", "replacement")
		in.IfMatch = 2
		refuseStart(t, h.Probes, in, agent.ErrProbeStore)
	})
	for name, statement := range map[string]string{
		"State":     "UPDATE agent_probes SET state = 'running'",
		"StartedAt": "UPDATE agent_probes SET started_at_ms = 0",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := open(t)
			id, err := h.Probes.Start(t.Context(), agent.ProbeInput{Pending: nil, IfMatch: 0})
			if err != nil {
				t.Fatal("inline start")
			}
			h.Exec(t, statement)
			checkCorruptProbe(t, h, id)
		})
	}
	t.Run("PendingID", func(t *testing.T) {
		t.Parallel()
		h := open(t)
		h.Exec(t, "INSERT INTO agent_probes (probe_id, started_at_ms, document_hash, state) VALUES "+
			"('canary/bad', 1, '"+strings.Repeat("0", 64)+"', 'pending')")
		refuseStart(t, h.Probes, putProbe(t, h.Connections, "probe-A", "original"), agent.ErrProbeStore)
		if _, _, err := h.Connections.Pending(t.Context(), "probe-A"); err != nil {
			t.Fatal("refused start changed the pending document")
		}
	})
}

func probeClock() time.Time { return time.Unix(1700000000, 0) }

func putProbe(t *testing.T, c agent.ConnectionStore, id agent.ProbeRef, model string) agent.ProbeInput {
	t.Helper()
	doc := mustParseConnectionSpec(
		t,
		`{"version":1,"format":"chat-completions","baseURL":"https://model.example.com","model":"`+model+`","auth":{"none":true},"outputTokens":{"field":"max_tokens","max":8192},"tools":{"choice":"auto","parallel":"omit"}}`,
	)
	entry := probeEntry()
	if err := c.PutPending(t.Context(), id, doc, entry); err != nil {
		t.Fatal("put pending")
	}
	return agent.ProbeInput{Pending: &agent.PendingDocument{Probe: id, Spec: doc, Version: 1}, IfMatch: 0}
}

func refuseStart(t *testing.T, p agent.Probes, in agent.ProbeInput, want error) {
	t.Helper()
	if id, err := p.Start(t.Context(), in); id != "" || !errors.Is(err, want) || err.Error() != want.Error() {
		t.Fatal("wrong start refusal")
	}
}

func wantProbe(t *testing.T, p agent.Probes, id agent.ProbeRef, state agent.CheckState) {
	t.Helper()
	got, err := p.Get(t.Context(), id)
	names := [...]agent.CheckName{"reach", "auth", "tools", "tool-result", "transport", "usage", "reasoning", "cache"}
	if err != nil || got.ID != id || got.State != state || len(got.Checks) != len(names) {
		t.Fatal("wrong probe state")
	}
	for i, name := range names {
		var want agent.CheckResult
		want.Name, want.State = name, state
		if got.Checks[i] != want {
			t.Fatal("wrong probe result")
		}
	}
}

func probeRateLimitTwoInstances(t *testing.T, open ProbeStores) {
	t.Helper()

	now := time.Unix(1700000000, 0)
	h := open(t, func() time.Time { return now })
	a, b := h.First, h.Second
	results := make(chan error, 7)
	for i := range 7 {
		p := []agent.Probes{a, b}[i%2]
		go func() {
			id, err := p.Start(t.Context(), agent.ProbeInput{Pending: nil, IfMatch: 0})
			if (id == "") != (err != nil) {
				t.Error("wrong start identity")
			}
			results <- err
		}()
	}
	refused := 0
	for range 7 {
		if err := <-results; err != nil {
			var limit *agent.ProbeRateLimitError
			if !errors.As(err, &limit) || limit.RetryAfter != time.Minute {
				t.Error("wrong refusal")
			}
			refused++
		}
	}
	if refused != 1 {
		t.Fatal("want one refusal")
	}
	now = now.Add(time.Minute)
	if _, err := a.Start(t.Context(), agent.ProbeInput{Pending: nil, IfMatch: 0}); err != nil {
		t.Fatal("expired starts counted")
	}
}

func probePending(t *testing.T, open ProbeStores) {
	t.Helper()

	h := open(t, probeClock)
	a, b, c := h.First, h.Second, h.Connections
	in := putProbe(t, c, "probe-A", "canary-model")
	id, err := a.Start(t.Context(), in)
	if err != nil || id != in.Pending.Probe {
		t.Fatal("wrong pending identity")
	}
	wantProbe(t, b, id, agent.CheckPending)
	inline, err := a.Start(t.Context(), agent.ProbeInput{Pending: nil, IfMatch: 0})
	if err != nil || inline == id {
		t.Fatal("inline start")
	}
	next := putProbe(t, c, "probe-B", "other")
	if _, err = b.Start(t.Context(), next); err != nil {
		t.Fatal("second start")
	}
	wantProbe(t, a, id, agent.CheckCanceled)
	if _, _, err = c.Pending(t.Context(), id); !errors.Is(err, agent.ErrNotFound) {
		t.Fatal("old document remains")
	}
	for range 2 {
		if err = a.Cancel(t.Context(), next.Pending.Probe); err != nil {
			t.Fatal("cancel")
		}
	}
	wantProbe(t, b, next.Pending.Probe, agent.CheckCanceled)
	wantProbe(t, b, inline, agent.CheckPending)
	if rows, listErr := c.PendingAll(t.Context()); listErr != nil || len(rows) != 0 {
		t.Fatal("pending documents remain")
	}
}

func probeStale(t *testing.T, open ProbeStores) {
	t.Helper()

	h := open(t, probeClock)
	a, b, c := h.First, h.Second, h.Connections
	in := putProbe(t, c, "probe-A", "original")
	in.IfMatch = 1
	refuseStart(t, a, in, agent.ErrProbeStale)
	in.IfMatch = 0
	in.Pending.Version++
	refuseStart(t, a, in, agent.ErrProbeStale)
	in.Pending.Version--
	other := putProbe(t, c, "probe-B", "canary")
	in.Pending.Probe = other.Pending.Probe
	refuseStart(t, a, in, agent.ErrProbeStale)
	in.Pending.Probe = "probe-A"
	id, err := a.Start(t.Context(), in)
	if err != nil {
		t.Fatal("start")
	}
	refuseStart(t, b, in, agent.ErrProbeStale)
	wantProbe(t, a, id, agent.CheckPending)
	replacement := putProbe(t, c, id, "replacement")
	if err = b.Cancel(t.Context(), id); !errors.Is(err, agent.ErrProbeStale) {
		t.Fatal("canceled a replacement")
	}
	wantProbe(t, a, id, agent.CheckPending)
	got, _, err := c.Pending(t.Context(), id)
	if err != nil || !reflect.DeepEqual(got, replacement.Pending.Spec) {
		t.Fatal("changed replacement")
	}
}

func probeEntry() audit.Entry {
	var e audit.Entry
	e.At, e.Namespace, e.Subject, e.Action = probeClock(), audit.ServerScope, "admin", "server:manage-agent"
	e.Kind, e.Outcome, e.Channel, e.Object = audit.KindChange, audit.OutcomeSuccess, audit.ChannelAPI, "agent"
	return e
}

func probeDisconnect(t *testing.T, open ProbeStores) {
	t.Helper()
	h := open(t, probeClock)
	a, b, c := h.First, h.Second, h.Connections
	in := putProbe(t, c, "probe-A", "original")
	id, err := a.Start(t.Context(), in)
	if err != nil {
		t.Fatal("start")
	}
	inline, err := b.Start(t.Context(), agent.ProbeInput{Pending: nil, IfMatch: 0})
	if err != nil {
		t.Fatal("inline")
	}
	wrong := probeEntry()
	wrong.Namespace = "canary"
	if err = c.Delete(t.Context(), wrong); !errors.Is(err, agent.ErrInvalid) {
		t.Fatal("accepted wrong scope")
	}
	wantProbe(t, b, id, agent.CheckPending)
	if err = c.Delete(t.Context(), probeEntry()); err != nil {
		t.Fatal("disconnect")
	}
	wantProbe(t, b, id, agent.CheckCanceled)
	wantProbe(t, a, inline, agent.CheckPending)
	if _, _, err = c.Pending(t.Context(), id); !errors.Is(err, agent.ErrNotFound) {
		t.Fatal("disconnect left a document")
	}
}

func probeInvalid(t *testing.T, open ProbeStores) {
	t.Helper()
	h := open(t, probeClock)
	a, b, c := h.First, h.Second, h.Connections
	in := putProbe(t, c, "probe-A", "original")
	in.Pending.Probe = "canary/invalid"
	refuseStart(t, a, in, agent.ErrInvalid)
	for id, want := range map[agent.ProbeRef]error{"bad/canary": agent.ErrInvalid, "missing": agent.ErrProbeNotFound} {
		got, err := a.Get(t.Context(), id)
		if !errors.Is(err, want) || err.Error() != want.Error() ||
			!reflect.DeepEqual(got, agent.ProbeResult{ID: "", State: "", Checks: nil}) {
			t.Fatal("wrong read refusal")
		}
		if err = b.Cancel(t.Context(), id); !errors.Is(err, want) || err.Error() != want.Error() {
			t.Fatal("wrong cancel refusal")
		}
	}
	in.Pending.Probe = "probe-A"
	id, err := a.Start(t.Context(), in)
	if err != nil {
		t.Fatal("start")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = b.Cancel(ctx, id); !errors.Is(err, agent.ErrProbeStore) {
		t.Fatal("wrong failed write")
	}
	got, err := a.Get(ctx, id)
	if !errors.Is(err, agent.ErrProbeStore) ||
		!reflect.DeepEqual(got, agent.ProbeResult{ID: "", State: "", Checks: nil}) {
		t.Fatal("wrong failed read")
	}
	wantProbe(t, b, id, agent.CheckPending)
}

func probeWindow(t *testing.T, open ProbeStores) {
	t.Helper()
	now := probeClock()
	h := open(t, func() time.Time { return now })
	a, b, c := h.First, h.Second, h.Connections
	in := putProbe(t, c, "pending", "original")
	id, err := a.Start(t.Context(), in)
	if err != nil {
		t.Fatal("start")
	}
	now = now.Add(time.Second)
	for range 5 {
		if _, err = b.Start(t.Context(), agent.ProbeInput{Pending: nil, IfMatch: 0}); err != nil {
			t.Fatal("inline start")
		}
	}
	other := putProbe(t, c, "next", "replacement")
	denied, err := a.Start(t.Context(), other)
	var limit *agent.ProbeRateLimitError
	if denied != "" || !errors.As(err, &limit) || limit.RetryAfter != 59*time.Second {
		t.Fatal("wrong retry interval")
	}
	wantProbe(t, b, id, agent.CheckPending)
	now = now.Add(59 * time.Second)
	if _, err = a.Start(t.Context(), other); err != nil {
		t.Fatal("start at window boundary")
	}
	refuseStart(t, b, agent.ProbeInput{Pending: nil, IfMatch: 0}, agent.ErrProbeRateLimited)
}

// ProbeStoredVersion changes only the stored version. A caller with the
// original document must not start or cancel against a different row.
func ProbeStoredVersion(t *testing.T, p agent.Probes, c agent.ConnectionStore, change func(version int64)) {
	t.Helper()
	in := putProbe(t, c, "probe-A", "original")
	change(2)
	refuseStart(t, p, in, agent.ErrProbeStale)
	change(1)
	id, err := p.Start(t.Context(), in)
	if err != nil {
		t.Fatal("start after restoring the version")
	}
	change(2)
	if err = p.Cancel(t.Context(), id); !errors.Is(err, agent.ErrProbeStale) {
		t.Fatal("canceled the wrong version")
	}
	wantProbe(t, p, id, agent.CheckPending)
	_, version, err := c.Pending(t.Context(), id)
	if err != nil || version != 2 {
		t.Fatal("changed the pending row")
	}
}

func checkCorruptProbe(t *testing.T, h ProbeRowsHarness, id agent.ProbeRef) {
	t.Helper()
	if _, err := h.Probes.Get(t.Context(), id); !errors.Is(err, agent.ErrProbeStore) {
		t.Fatal("read a corrupt probe row")
	}
	if !usageRefusal(h.Probes.RecordProbeUsage(t.Context(), usageSample(id)), agent.ErrProbeStore) {
		t.Fatal("recorded usage for a corrupt probe")
	}
	if err := h.Probes.Cancel(t.Context(), id); !errors.Is(err, agent.ErrProbeStore) {
		t.Fatal("canceled a corrupt probe row")
	}
}
