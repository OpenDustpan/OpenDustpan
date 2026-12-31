package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
)

// AgentProbes stores the probe state of one installation.
type AgentProbes struct {
	s   *Store
	now func() time.Time
}

// AgentProbes returns the installation probe store with the server clock.
func (s *Store) AgentProbes(now func() time.Time) AgentProbes { return AgentProbes{s: s, now: now} }

// Start implements agent.Probes.
func (p AgentProbes) Start(ctx context.Context, in agent.ProbeInput) (agent.ProbeRef, error) {
	if p.now == nil {
		return "", agent.ErrProbeStore
	}
	id, hash, err := in.ProbeIdentity()
	if err != nil {
		return "", err
	}
	err = p.write(ctx, func(q *db.Queries) error {
		nowMs := p.now().UnixMilli()
		starts, readErr := q.ListAgentProbeStarts(ctx, nowMs-time.Minute.Milliseconds())
		if readErr != nil {
			return agent.ErrProbeStore
		}
		if limit := agent.CheckProbeStarts(nowMs, starts); limit != nil {
			return limit
		}
		if startErr := checkProbeStart(ctx, q, id, in.IfMatch, hash); startErr != nil {
			return startErr
		}
		n, insertErr := q.InsertAgentProbe(
			ctx,
			db.InsertAgentProbeParams{ProbeID: string(id), DocumentHash: hash, StartedAtMs: nowMs},
		)
		if insertErr != nil {
			return agent.ErrProbeStore
		}
		if n != 1 {
			return agent.ErrProbeStale
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

func checkProbeStart(ctx context.Context, q *db.Queries, id agent.ProbeRef, ifMatch int64, hash string) error {
	// A restore retains usage but drops probe state. Never reuse that key.
	used, err := q.HasAgentProbeUsage(ctx, string(id))
	if err != nil {
		return agent.ErrProbeStore
	}
	if used {
		return agent.ErrProbeStale
	}
	// An inline probe has no pending document and cancels no other probe.
	if hash == "" {
		return nil
	}
	current, err := q.GetAgentConnectionCurrent(ctx)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return agent.ErrProbeStore
	}
	if err == nil {
		spec, parseErr := parseStoredSpec(current.Document)
		if parseErr != nil || int64(spec.Version()) != current.Version {
			return agent.ErrProbeStore
		}
	}
	if current.Version != ifMatch {
		return agent.ErrProbeStale
	}
	if matchErr := matchProbeDocument(ctx, q, id, hash); matchErr != nil {
		return matchErr
	}
	return cancelPendingProbes(ctx, q)
}

func matchProbeDocument(ctx context.Context, q *db.Queries, id agent.ProbeRef, hash string) error {
	row, err := q.GetAgentConnectionPending(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return agent.ErrProbeStale
	}
	if err != nil {
		return agent.ErrProbeStore
	}
	if row.Version != 1 || agent.ProbeFingerprint(id, row.Document) != hash {
		return agent.ErrProbeStale
	}
	return nil
}

func readProbe(ctx context.Context, q *db.Queries, id agent.ProbeRef) (db.AgentProbe, error) {
	row, err := q.GetAgentProbe(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return db.AgentProbe{}, agent.ErrProbeNotFound
	}
	if err != nil || row.ProbeID != string(id) || row.StartedAtMs <= 0 {
		return db.AgentProbe{}, agent.ErrProbeStore
	}
	switch agent.CheckState(row.State) {
	case agent.CheckPending, agent.CheckCanceled:
		return row, nil
	default:
		return db.AgentProbe{}, agent.ErrProbeStore
	}
}

// RecordProbeUsage implements agent.Probes. A call that finished after
// cancellation still cost tokens. This write cannot advance a probe.
func (p AgentProbes) RecordProbeUsage(ctx context.Context, rec agent.ProbeUsage) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	return p.write(ctx, func(q *db.Queries) error {
		row, err := readProbe(ctx, q, rec.Probe)
		if err != nil {
			return err
		}
		if rec.At.UnixMilli() < row.StartedAtMs {
			return agent.ErrInvalid
		}
		err = q.InsertAgentProbeUsage(ctx, db.InsertAgentProbeUsageParams{
			ProbeID: string(rec.Probe), CheckName: string(rec.Check), Attempt: rec.Attempt,
			Model: rec.Model, ProviderRequestID: rec.ProviderRequestID,
			InputTokens: rec.Usage.InputTokens, OutputTokens: rec.Usage.OutputTokens,
			CacheReadTokens: rec.Usage.CacheReadTokens, CacheWriteTokens: rec.Usage.CacheWriteTokens,
			RecordedAtMs: rec.At.UnixMilli(),
		})
		if err != nil {
			return agent.ErrProbeStore
		}
		return nil
	})
}

// Get implements agent.Probes.
func (p AgentProbes) Get(ctx context.Context, id agent.ProbeRef) (agent.ProbeResult, error) {
	if id.Validate() != nil {
		return agent.ProbeResult{}, agent.ErrInvalid
	}
	p.s.mu.RLock()
	defer p.s.mu.RUnlock()
	row, err := readProbe(ctx, p.s.queries, id)
	if err != nil {
		return agent.ProbeResult{}, err
	}
	return agent.NewProbeResult(id, agent.CheckState(row.State)), nil
}

// Cancel implements agent.Probes.
func (p AgentProbes) Cancel(ctx context.Context, id agent.ProbeRef) error {
	if id.Validate() != nil {
		return agent.ErrInvalid
	}
	return p.write(ctx, func(q *db.Queries) error { return cancelProbe(ctx, q, id) })
}

func cancelPendingProbes(ctx context.Context, q *db.Queries) error {
	ids, err := q.ListAgentPendingProbes(ctx)
	if err != nil {
		return agent.ErrProbeStore
	}
	for _, id := range ids {
		if agent.ProbeRef(id).Validate() != nil {
			return agent.ErrProbeStore
		}
		if cancelErr := cancelProbe(ctx, q, agent.ProbeRef(id)); cancelErr != nil {
			return cancelErr
		}
	}
	return nil
}

func cancelProbe(ctx context.Context, q *db.Queries, id agent.ProbeRef) error {
	row, err := readProbe(ctx, q, id)
	if err != nil {
		return err
	}
	if agent.CheckState(row.State) == agent.CheckCanceled {
		return nil
	}
	if row.DocumentHash != "" {
		if matchErr := matchProbeDocument(ctx, q, id, row.DocumentHash); matchErr != nil {
			return matchErr
		}
		if refsErr := q.DeleteAgentSecretRefs(ctx, id.DocumentRef()); refsErr != nil {
			return agent.ErrProbeStore
		}
		if n, delErr := q.DeleteAgentConnectionPending(ctx, string(id)); delErr != nil || n != 1 {
			return agent.ErrProbeStore
		}
	}
	if n, updateErr := q.CancelAgentProbe(ctx, string(id)); updateErr != nil || n != 1 {
		return agent.ErrProbeStore
	}
	return nil
}

// write serializes starts with connection changes across all handles.
// The immediate transaction takes the writer lock before the count.
func (p AgentProbes) write(ctx context.Context, fn func(*db.Queries) error) error {
	p.s.mu.RLock()
	defer p.s.mu.RUnlock()
	var refusal error
	err := p.s.inTx(ctx, func(q *db.Queries) error {
		refusal = fn(q)
		return refusal
	})
	if err != nil && refusal == nil {
		return agent.ErrProbeStore
	}
	return refusal
}
