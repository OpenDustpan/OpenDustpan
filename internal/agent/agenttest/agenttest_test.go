// Tests for the conformance suites. Each suite runs against a small fake in
// memory that keeps the contract, so the cases themselves run on each change.
// The fakes are not adapters: they hold no provider, no job model and no SQL.
package agenttest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/durable/durabletest"
	"opendustpan.org/opendustpan/pkg/identity"
)

func TestModelSuite(t *testing.T) {
	t.Parallel()

	agenttest.RunModel(t, func(t *testing.T, s agenttest.Scenario) agent.Model {
		t.Helper()

		return fakeModel{scenario: s}
	})
}

func TestRunStoreSuite(t *testing.T) {
	t.Parallel()

	agenttest.RunRunStore(t, func(t *testing.T) agenttest.RunHarness {
		t.Helper()

		ops := durabletest.NewMem().Store()

		return agenttest.RunHarness{
			Runs: newFakeRuns(ops),
			Ops:  ops,
		}
	})
}

func actor(subject string) agent.Actor {
	return agent.Actor{
		Principal:         principal(subject),
		Agent:             agent.Ref{Channel: agent.ChannelAgent, RunID: "run-1", SessionID: ""},
		BreakGlassSession: false,
		ServicePrincipal:  false,
	}
}

// serviceActor is actor(subject) as a service principal.
func serviceActor(subject string) agent.Actor {
	a := actor(subject)
	a.ServicePrincipal = true

	return a
}

func principal(subject string) identity.Principal {
	return identity.Principal{
		Subject:                subject,
		DisplayName:            subject,
		Admin:                  false,
		TokenID:                "",
		TokenExpiresAt:         time.Time{},
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Kind:                   "",
		Credential:             "",
		JobID:                  "",
	}
}

// fakeModel plays one scenario. Its errors never hold the request.
type fakeModel struct {
	scenario agenttest.Scenario
}

func (fakeModel) Info() agent.ModelInfo { return agent.ModelInfo{Provider: "fake", Model: "fake-1"} }

func (m fakeModel) Complete(ctx context.Context, req agent.ModelRequest) (agent.ModelResponse, error) {
	var zero agent.ModelResponse
	if len(req.Messages) == 0 || req.MaxOutputTokens <= 0 {
		return zero, agent.ErrInvalid
	}

	errs := map[agenttest.Scenario]error{
		agenttest.ScenarioRateLimited: agent.RateLimitError{RetryAfter: 7 * time.Second},
		agenttest.ScenarioUnavailable: agent.ErrModelUnavailable,
		agenttest.ScenarioAuth:        agent.ErrModelAuth,
		agenttest.ScenarioBadRequest:  agent.ErrModelRequest,
		agenttest.ScenarioTooLong:     agent.ErrContextTooLong,
		agenttest.ScenarioRefusal:     agent.ErrModelRefused,
		agenttest.ScenarioQuota:       agent.ErrModelQuota,
	}
	if err, ok := errs[m.scenario]; ok {
		return zero, err
	}

	usage := agent.Usage{InputTokens: 12, OutputTokens: 3, CacheReadTokens: 0, CacheWriteTokens: 0}

	switch m.scenario { //nolint:exhaustive // The error scenarios returned above, and text is the default.
	case agenttest.ScenarioHang:
		<-ctx.Done()

		return zero, fmt.Errorf("fake model: %w", ctx.Err())
	case agenttest.ScenarioToolCall:
		part := agenttest.TextPart("")
		part.Kind = agent.PartToolCall
		part.Call = agent.ToolCall{
			ID:        "c1",
			Name:      agent.ToolDescribeUnit,
			Arguments: json.RawMessage(`{"unit":"pulumi:acme/web"}`),
		}

		return agent.ModelResponse{
			Message:   agent.Message{Role: agent.RoleAssistant, Parts: []agent.Part{part}},
			Stop:      agent.StopToolUse,
			Usage:     usage,
			Model:     "fake-1",
			RequestID: "",
		}, nil
	default:
		return agent.ModelResponse{
			Message:   agent.Message{Role: agent.RoleAssistant, Parts: []agent.Part{agenttest.TextPart("It failed.")}},
			Stop:      agent.StopEnd,
			Usage:     usage,
			Model:     "fake-1",
			RequestID: "",
		}, nil
	}
}

// fakeRuns is a run store in memory on a durable store in memory. A fenced
// write records its step first and then writes, which is enough for tests
// in one process.
type fakeRuns struct {
	mu         sync.Mutex
	ops        durable.Store
	runs       []agent.Run
	transcript map[agent.RunID][]agent.TranscriptEntry
	ledger     map[string]bool
	reveals    map[agent.RunID][]agent.SealedReveal
	// turns maps a run to the start of its latest turn operation.
	turns map[agent.RunID]durable.StartRequest
}

func newFakeRuns(ops durable.Store) *fakeRuns {
	return &fakeRuns{
		mu:         sync.Mutex{},
		ops:        ops,
		runs:       nil,
		transcript: map[agent.RunID][]agent.TranscriptEntry{},
		ledger:     map[string]bool{},
		reveals:    map[agent.RunID][]agent.SealedReveal{},
		turns:      map[agent.RunID]durable.StartRequest{},
	}
}

func (f *fakeRuns) Create(ctx context.Context, req agent.NewRun) (agent.Run, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var zero agent.Run

	if !validNewRun(req) {
		return zero, false, agent.ErrInvalid
	}

	active, i := f.activeOf(req.Subject), f.keyIndex(req.Key)

	switch {
	case i >= 0 && f.runs[i].Subject != req.Subject:
		return zero, false, agent.ErrKeyConflict
	case i >= 0:
		return f.runs[i], false, nil
	case active >= req.Limits.MaxActiveForSubject || f.activeOf("") >= req.Limits.MaxActive:
		return zero, false, agent.ErrConcurrencyLimit
	default:
	}

	if _, _, err := f.ops.Start(ctx, req.First); err != nil {
		return zero, false, fmt.Errorf("start the first turn: %w", err)
	}

	run := agent.Run{
		ID:           req.ID,
		Key:          req.Key,
		Subject:      req.Subject,
		CredentialID: req.CredentialID,
		Namespace:    req.Namespace,
		Parent:       req.Parent,
		Model:        req.Model,
		State:        agent.StatePending,
		Stop:         "",
		LastError:    "",
		Limits:       req.Limits,
		Progress:     agent.Progress{Turns: 0, ToolCalls: 0, Usage: zero.Ledger, Elapsed: 0},
		Ledger:       zero.Ledger,
		ReadPlainSecrets: f.parentRevealed(
			req.Parent,
		),
		CancelRequested: false,
		CanceledBy:      "",
		CreatedAt:       time.Now(),
		EndedAt:         time.Time{},
	}
	f.runs = append(f.runs, run)
	f.turns[run.ID] = req.First
	f.transcript[run.ID] = []agent.TranscriptEntry{{
		Run: run.ID, Turn: 0, Index: 0, At: run.CreatedAt,
		Message: agent.Message{Role: agent.RoleUser, Parts: []agent.Part{agenttest.TextPart(req.Prompt)}},
	}}

	return run, true, nil
}

func (f *fakeRuns) Get(_ context.Context, id agent.RunID) (agent.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	i := f.index(id)
	if i < 0 {
		var zero agent.Run

		return zero, agent.ErrNotFound
	}

	return f.runs[i], nil
}

func (f *fakeRuns) List(_ context.Context, filter agent.RunFilter) ([]agent.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if filter.Limit < 1 || filter.Limit > agent.MaxRunList {
		return nil, agent.ErrInvalid
	}

	var out []agent.Run

	for i := range slices.Backward(f.runs) {
		if filter.Subject != "" && f.runs[i].Subject != filter.Subject {
			continue
		}

		out = append(out, f.runs[i])
		if len(out) == filter.Limit {
			break
		}
	}

	return out, nil
}

func (f *fakeRuns) Transcript(_ context.Context, id agent.RunID) ([]agent.TranscriptEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.index(id) < 0 {
		return nil, agent.ErrNotFound
	}

	return slices.Clone(f.transcript[id]), nil
}

func (f *fakeRuns) RecordTurn(
	ctx context.Context,
	fence durable.StepFence,
	rec agent.TurnRecord,
	next durable.StartRequest,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	i := f.index(rec.Run)
	if i < 0 {
		return agent.ErrNotFound
	}

	for j := range rec.Reveals {
		if !rec.Reveals[j].ExpiresAt.After(rec.Reveals[j].At) {
			return agent.ErrInvalid
		}
	}

	if err := f.ops.RecordStep(ctx, fence, nil); err != nil {
		return fmt.Errorf("record the turn: %w", err)
	}

	for n, m := range rec.Messages {
		f.transcript[rec.Run] = append(f.transcript[rec.Run], agent.TranscriptEntry{
			Run: rec.Run, Turn: rec.Turn, Index: n, Message: m, At: time.Now(),
		})
	}

	f.runs[i].Progress = rec.Progress
	f.runs[i].State = agent.StateRunning

	if len(rec.Reveals) > 0 {
		f.reveals[rec.Run] = append(f.reveals[rec.Run], rec.Reveals...)
		f.runs[i].ReadPlainSecrets = true
	}

	if rec.Shred {
		delete(f.reveals, rec.Run)
	}

	if next.Key == "" {
		return nil
	}

	if _, _, err := f.ops.Start(ctx, next); err != nil {
		return fmt.Errorf("start the next turn: %w", err)
	}

	f.turns[rec.Run] = next

	return nil
}

func (f *fakeRuns) Reveals(_ context.Context, id agent.RunID) ([]agent.SealedReveal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.index(id) < 0 {
		return nil, agent.ErrNotFound
	}

	now := time.Now()

	return slices.DeleteFunc(slices.Clone(f.reveals[id]), func(r agent.SealedReveal) bool {
		return !r.ExpiresAt.After(now)
	}), nil
}

func (f *fakeRuns) SweepReveals(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	now, swept := time.Now(), 0

	for id, reveals := range f.reveals {
		kept := slices.DeleteFunc(reveals, func(r agent.SealedReveal) bool { return !r.ExpiresAt.After(now) })
		swept += len(reveals) - len(kept)
		f.reveals[id] = kept
	}

	return swept, nil
}

func (f *fakeRuns) Orphans(ctx context.Context, limit int) ([]agent.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if limit < 1 || limit > agent.MaxRunList {
		return nil, agent.ErrInvalid
	}

	var out []agent.Run

	for i := range f.runs {
		if len(out) == limit {
			break
		}

		if f.runs[i].State.Terminal() {
			continue
		}

		op, err := f.turnOf(ctx, f.runs[i].ID)
		if err != nil {
			return nil, err
		}

		if op.State.Terminal() {
			out = append(out, f.runs[i])
		}
	}

	return out, nil
}

func (f *fakeRuns) Reap(ctx context.Context, id agent.RunID) (agent.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var zero agent.Run

	i := f.index(id)

	switch {
	case i < 0:
		return zero, agent.ErrNotFound
	case f.runs[i].State.Terminal():
		return zero, agent.ErrFinished
	default:
	}

	op, err := f.turnOf(ctx, id)
	if err != nil {
		return zero, err
	}

	r := &f.runs[i]

	switch {
	case !op.State.Terminal():
		return zero, agent.ErrTurnActive
	case r.CancelRequested || op.State == durable.StateCanceled:
		r.State, r.Stop = agent.StateCanceled, agent.StopCanceled
	default:
		r.State, r.Stop, r.LastError = agent.StateFailed, agent.StopTurnFailed, agent.ErrTurnFailed.Error()
	}

	r.EndedAt = time.Now()
	delete(f.reveals, id)

	return *r, nil
}

func (f *fakeRuns) RecordUsage(_ context.Context, rec agent.UsageRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	i := f.index(rec.Run)
	if i < 0 {
		return agent.ErrNotFound
	}

	key := fmt.Sprintf("%s/%d/%d", rec.Run, rec.Turn, rec.Claim)
	if !f.ledger[key] {
		f.ledger[key] = true
		f.runs[i].Ledger = f.runs[i].Ledger.Add(rec.Usage)
	}

	return nil
}

func (f *fakeRuns) RequestCancel(_ context.Context, id agent.RunID, by string) (agent.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var zero agent.Run

	i := f.index(id)

	switch {
	case i < 0:
		return zero, agent.ErrNotFound
	case f.runs[i].State.Terminal():
		return zero, agent.ErrFinished
	case !f.runs[i].CancelRequested:
		f.runs[i].CancelRequested, f.runs[i].CanceledBy = true, by
	default:
	}

	return f.runs[i], nil
}

func (f *fakeRuns) Finish(ctx context.Context, fence durable.StepFence, end agent.RunEnd) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	i := f.index(end.Run)

	switch {
	case !end.State.Terminal():
		return agent.ErrInvalid
	case i < 0:
		return agent.ErrNotFound
	default:
	}

	if err := f.ops.RecordStep(ctx, fence, nil); err != nil {
		return fmt.Errorf("finish the run: %w", err)
	}

	if f.runs[i].CancelRequested {
		end.State, end.Stop = agent.StateCanceled, agent.StopCanceled
	}

	f.runs[i].State, f.runs[i].Stop, f.runs[i].LastError, f.runs[i].EndedAt = end.State, end.Stop, end.LastError, time.Now()
	delete(f.reveals, end.Run)

	return nil
}

// turnOf returns the latest turn operation of the run id. The caller holds
// the lock. A second start with one key returns the operation.
func (f *fakeRuns) turnOf(ctx context.Context, id agent.RunID) (durable.Operation, error) {
	op, _, err := f.ops.Start(ctx, f.turns[id])
	if err != nil {
		return op, fmt.Errorf("read the turn of run %s: %w", id, err)
	}

	return op, nil
}

func (f *fakeRuns) index(id agent.RunID) int {
	return slices.IndexFunc(f.runs, func(r agent.Run) bool { return r.ID == id })
}

// activeOf returns the number of runs of subject that did not end, or of
// every subject for "".
func (f *fakeRuns) activeOf(subject string) int {
	active := 0

	for i := range f.runs {
		if (subject == "" || f.runs[i].Subject == subject) && !f.runs[i].State.Terminal() {
			active++
		}
	}

	return active
}

// parentRevealed reports whether the run parent read secret values.
func (f *fakeRuns) parentRevealed(parent agent.RunID) bool {
	i := f.index(parent)

	return i >= 0 && f.runs[i].ReadPlainSecrets
}

// keyIndex returns the index of the run that key names, or -1.
func (f *fakeRuns) keyIndex(key string) int {
	return slices.IndexFunc(f.runs, func(r agent.Run) bool { return r.Key == key })
}

func validNewRun(req agent.NewRun) bool {
	return req.ID != "" && req.Key != "" && req.Subject != "" && req.Prompt != "" && req.Limits.Validate() == nil
}

// allowAllReap is the authorizer of a test of the reap that does not test the
// authorization: it allows each action.
type allowAllReap struct{}

func (allowAllReap) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

// discardRefusals is the refusal auditor of a test that expects no refusal.
type discardRefusals struct{}

func (discardRefusals) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	return e, nil
}

// reapConfig returns the configuration of a reap of runs as the principal of
// its purpose, with an authorizer that allows it.
func reapConfig(runs agent.RunStore) agent.ReapConfig {
	return agent.ReapConfig{
		Principal: principal("housekeeping:agent-reaper"), Authorizer: allowAllReap{}, Audit: discardRefusals{},
		Runs: runs, Now: time.Now,
	}
}

func TestReap(t *testing.T) {
	t.Parallel()

	ops := durabletest.NewMem().Store()
	runs := newFakeRuns(ops)
	run := orphanWithExpiredReveal(t, ops, runs)

	cfg := reapConfig(runs)

	spec := agent.ReapKind(cfg)
	if spec.Kind != agent.KindReap || len(spec.Steps) != 1 || agent.ReapSchedule().Kind != agent.KindReap {
		t.Fatalf("ReapKind() = %+v, want one step of the kind of the reap schedule", spec)
	}

	var sc durable.StepContext

	out, err := spec.Steps[0].Run(t.Context(), sc)
	if err != nil || string(out) != `{"swept":1,"reaped":1}` {
		t.Fatalf("reap step = %s, %v, want one reveal swept and one run reaped", out, err)
	}

	got, err := runs.Get(t.Context(), run)
	if err != nil || got.State != agent.StateFailed || got.Stop != agent.StopTurnFailed {
		t.Fatalf("Get() = %+v, %v, want the run failed with turn-failed", got, err)
	}

	if res, err := agent.Reap(t.Context(), cfg); err != nil || res != (agent.ReapResult{Swept: 0, Reaped: 0}) {
		t.Fatalf("second Reap() = %+v, %v, want nothing to do", res, err)
	}
}

// orphanWithExpiredReveal makes a run with an expired reveal whose turn
// operation failed for good, and returns its ID.
func orphanWithExpiredReveal(t *testing.T, ops durable.Store, runs *fakeRuns) agent.RunID {
	t.Helper()

	run, _, err := runs.Create(t.Context(), agenttest.NewRunFor("ana", "k1"))
	if err != nil {
		t.Fatalf("Create() = %v", err)
	}

	op, err := ops.Claim(t.Context(), durable.ClaimRequest{
		Owner: "test", Kinds: []durable.Kind{agent.KindTurn}, MaxVersions: nil, Lease: time.Minute,
		TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("Claim() = %v", err)
	}

	at := time.Now().Add(-time.Hour)
	expired := agent.SealedReveal{
		Run: run.ID, Turn: 1, CallID: "call-1", WrappedKey: []byte("k"), Content: []byte("c"), Values: []byte("v"),
		At: at, ExpiresAt: at.Add(time.Minute),
	}
	rec := agent.TurnRecord{
		Run:      run.ID,
		Turn:     1,
		Messages: nil,
		Progress: run.Progress,
		Reveals:  []agent.SealedReveal{expired},
		Shred:    false,
	}
	none := durable.StartRequest{Key: "", Kind: "", Version: 0, Input: nil}

	err = runs.RecordTurn(t.Context(), op.Claim.Step(agent.StepTools), rec, none)
	if err != nil {
		t.Fatalf("RecordTurn() = %v", err)
	}

	err = ops.Fail(t.Context(), op.Claim, durable.Failure{Message: "failed", Final: true, RetryAfter: 0})
	if err != nil {
		t.Fatalf("Fail() = %v", err)
	}

	return run.ID
}
