package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

const (
	// decisionRecordPruneScheduleName is the schedule of the prune of the
	// expired decision records.
	decisionRecordPruneScheduleName = "decision-record-prune"
	// kindDecisionRecordPrune is the runner kind of that schedule.
	kindDecisionRecordPrune durable.Kind = decisionRecordPruneScheduleName
	// decisionRecordPruneEvery is the period of the schedule. It is fixed:
	// a shorter period has no use, and one hour makes a change of the
	// retention take effect within the hour.
	decisionRecordPruneEvery = time.Hour
	// decisionRecordPruneTimeout is the longest time that one run starts new
	// batches. The next run continues.
	decisionRecordPruneTimeout = 10 * time.Minute
	// maxPruneBatchesPerRun is the most batches that one run starts, so a
	// backlog shrinks without one run holding the lease without a bound.
	maxPruneBatchesPerRun = 100
)

// The audit entry of each batch of the prune.
const (
	decisionRecordPruneAction = "decision-record.pruned"
	decisionRecordPruneObject = "decision-records"
	decisionRecordPruneReason = "scheduled prune of the decision records older than %d hours"
)

// The reasons that a run of the prune stopped.
const (
	recordPruneStopShortBatch  = "short batch"
	recordPruneStopMaxBatches  = "max batches"
	recordPruneStopTimeBound   = "time bound"
	recordPruneStopContext     = "context ended"
	recordPruneStopKeepForever = "keep forever"
	recordPruneStopError       = "error"
)

// recordPruneResult is the result of one run of the prune.
type recordPruneResult struct {
	// Namespaces is the count of namespaces that the run read.
	Namespaces int `json:"namespaces"`
	// Skipped is the count of namespaces that the run did not prune: the
	// server scope and a namespace with a stale fence.
	Skipped int `json:"skipped"`
	// Batches is the count of batches that the run started.
	Batches int `json:"batches"`
	// Deleted is the count of records that the run deleted.
	Deleted int64 `json:"deleted"`
	// StopReason is why the run stopped.
	StopReason string `json:"stopReason"`
}

// failedRun returns the result of a run that stopped at reason before it
// read a namespace.
func failedRun(reason string) recordPruneResult {
	return recordPruneResult{
		Namespaces: 0, Skipped: 0, Batches: 0, Deleted: 0, StopReason: reason,
	}
}

// prunePlan holds what one run of the prune uses for each namespace: the
// request of each batch, the time after which the run starts no batch, and
// the reason text of the audit entry of each batch.
type prunePlan struct {
	req      gate.PruneRequest
	deadline time.Time
	reason   string
}

// pruneDelta holds what one namespace added to the result of the run.
type pruneDelta struct {
	skipped bool
	batches int
	deleted int64
}

// noDelta is the delta of a namespace that the run did not prune.
func noDelta() pruneDelta {
	return pruneDelta{skipped: false, batches: 0, deleted: 0}
}

// markSkipped marks d as skipped.
func markSkipped(d pruneDelta) pruneDelta {
	d.skipped = true

	return d
}

// recordRetentionReader reads the effective value of the retention setting.
type recordRetentionReader interface {
	Effective(ctx context.Context, scope setting.Scope, key string) (setting.Item, error)
}

// recordPruner deletes the expired state.write decision records of each
// namespace. Only its constructor makes a value.
type recordPruner struct {
	records    gate.Records
	namespaces namespace.Store
	settings   recordRetentionReader
	now        func() time.Time
	logger     *slog.Logger
}

// newRecordPruner returns the pruner over the ports, or nil when a port is
// missing.
func newRecordPruner(
	records gate.Records, namespaces namespace.Store, settings recordRetentionReader,
	now func() time.Time, logger *slog.Logger,
) *recordPruner {
	if records == nil || namespaces == nil || settings == nil || now == nil {
		return nil
	}

	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &recordPruner{
		records: records, namespaces: namespaces, settings: settings, now: now, logger: logger,
	}
}

// recordPrunerOf returns the pruner of the server settings, or nil when the
// namespace store is not a gate.Store or the server keeps no settings.
func recordPrunerOf(cfg *settings) *recordPruner {
	store, ok := cfg.namespaceStore.(gate.Store)
	if !ok {
		return nil
	}

	settings := newSettingService(cfg, cfg.namespaceStore)
	if settings == nil {
		return nil
	}

	return newRecordPruner(store.Records(), cfg.namespaceStore, settings, cfg.now, cfg.logger)
}

// run deletes the expired decision records of each namespace, in batches,
// and logs the summary of the run with its stop reason.
func (p *recordPruner) run(ctx context.Context) (recordPruneResult, error) {
	res, err := p.runOnce(ctx)

	p.logger.InfoContext(ctx, "decision record prune: the run stopped",
		slog.Int("namespaces", res.Namespaces), slog.Int("skipped", res.Skipped),
		slog.Int("batches", res.Batches), slog.Int64("deleted", res.Deleted),
		slog.String("stop_reason", res.StopReason))

	return res, err
}

// runOnce runs the prune once: it reads the retention, lists the namespaces
// and prunes each one.
func (p *recordPruner) runOnce(ctx context.Context) (recordPruneResult, error) {
	if p == nil || p.records == nil || p.namespaces == nil || p.settings == nil || p.now == nil {
		return failedRun(recordPruneStopError), fmt.Errorf("%w: record pruner", namespace.ErrMissingDependency)
	}

	period, keepForever, err := p.retention(ctx)
	if err != nil {
		return failedRun(recordPruneStopError), err
	}

	if keepForever {
		return failedRun(recordPruneStopKeepForever), nil
	}

	cutoff := p.now().Add(-period)

	// Defense in depth: Records.PruneExpired checks the request too. This
	// check stays so that a zero value cannot reach the delete path.
	req, err := gate.NewPruneRequest(cutoff, gate.MaxPruneBatch)
	if err != nil {
		return failedRun(recordPruneStopError), fmt.Errorf("decision record prune request: %w", err)
	}

	namespaces, err := p.namespaces.ListNamespaces(ctx)
	if err != nil {
		return failedRun(recordPruneStopError),
			fmt.Errorf("list the namespaces for the decision record prune: %w", err)
	}

	plan := prunePlan{
		req:      req,
		deadline: p.now().Add(decisionRecordPruneTimeout),
		reason:   fmt.Sprintf(decisionRecordPruneReason, int64(period/time.Hour)),
	}

	return p.pruneNamespaces(ctx, namespaces, plan)
}

// retention reads the effective value of the retention setting and parses
// it. keepForever is true for the default 0. A parse error fails the run.
func (p *recordPruner) retention(ctx context.Context) (time.Duration, bool, error) {
	item, err := p.settings.Effective(ctx, setting.InstallationScope(), gate.RetentionKey)
	if err != nil {
		return 0, false, fmt.Errorf("read the decision record retention: %w", err)
	}

	period, keepForever, err := gate.RetentionPeriod(item.Value)
	if err != nil {
		return 0, false, fmt.Errorf("decision record retention: %w", err)
	}

	return period, keepForever, nil
}

// pruneNamespaces prunes each namespace of the list. A namespace with the
// server scope or a stale fence is skipped. A namespace that stops the run
// at the batch cap, at the deadline or at the end of the context ends the
// run, and the next run continues.
func (p *recordPruner) pruneNamespaces(
	ctx context.Context, namespaces []namespace.Namespace, plan prunePlan,
) (recordPruneResult, error) {
	res := failedRun(recordPruneStopShortBatch)

	for _, ns := range namespaces {
		delta, stop, err := p.pruneListed(ctx, ns, plan, maxPruneBatchesPerRun-res.Batches)
		res.Namespaces++

		if delta.skipped {
			res.Skipped++
		}

		res.Batches += delta.batches
		res.Deleted += delta.deleted

		switch {
		case err != nil && stop != "":
			res.StopReason = stop

			return res, err
		case err != nil:
			res.StopReason = recordPruneStopError

			return res, err
		case stop != "":
			res.StopReason = stop

			return res, nil
		case res.Batches >= maxPruneBatchesPerRun:
			// A short batch or stale fence also spends the last slot.
			res.StopReason = recordPruneStopMaxBatches

			return res, nil
		}
	}

	return res, nil
}

// pruneListed prunes one namespace of the list. It skips the server scope,
// starts no batch for a namespace with no expired record, and names in stop
// the reason that stops the run after the namespace.
func (p *recordPruner) pruneListed(
	ctx context.Context, ns namespace.Namespace, plan prunePlan, remaining int,
) (pruneDelta, string, error) {
	if ns.Name == audit.ServerScope {
		// Defense in depth: Records.PruneExpired refuses audit.ServerScope
		// too. This check stays so that a namespace list cannot pass the
		// installation scope to a delete.
		p.logger.WarnContext(ctx, "decision record prune: skipped the server scope",
			slog.String("namespace", ns.Name.String()))

		return markSkipped(noDelta()), "", nil
	}

	found, err := p.records.Query(ctx, ns.Name, gate.RecordQuery{
		Point: gate.PointStateWrite, From: time.Unix(0, 0), To: plan.req.Cutoff(), Limit: 1,
	})
	if err != nil {
		return noDelta(), "", fmt.Errorf("find the expired decision records of %s: %w", ns.Name, err)
	}

	if len(found) == 0 {
		return noDelta(), "", nil
	}

	return p.pruneBatches(ctx, ns, plan, remaining)
}

// pruneBatches deletes the expired records of one namespace in batches, and
// names in stop the reason that stops the run after the namespace.
func (p *recordPruner) pruneBatches(
	ctx context.Context, ns namespace.Namespace, plan prunePlan, remaining int,
) (pruneDelta, string, error) {
	out := noDelta()

	for {
		if err := ctx.Err(); err != nil {
			return out, recordPruneStopContext,
				fmt.Errorf("the run of the decision record prune ended: %w", err)
		}

		if out.batches >= remaining {
			return out, recordPruneStopMaxBatches, nil
		}

		if p.now().After(plan.deadline) {
			return out, recordPruneStopTimeBound, nil
		}

		out.batches++
		deleted, skipped, err := p.pruneBatch(ctx, ns, plan)
		if skipped {
			return markSkipped(out), "", nil
		}

		if err != nil {
			return out, "", fmt.Errorf("prune the decision records of %s: %w", ns.Name, err)
		}

		out.deleted += deleted

		if deleted < int64(plan.req.Batch()) {
			return out, "", nil
		}
	}
}

// pruneBatch deletes one batch of the namespace. skipped is true when the
// fence of the namespace is stale; the next run tries the namespace again.
func (p *recordPruner) pruneBatch(
	ctx context.Context, ns namespace.Namespace, plan prunePlan,
) (int64, bool, error) {
	ids, err := p.records.PruneExpired(ctx, ns.Name, plan.req, ns.Fence(), p.batchEntry(ctx, ns, plan))
	if err != nil {
		if errors.Is(err, namespace.ErrFenced) {
			p.logger.WarnContext(ctx, "decision record prune: skipped a fenced namespace",
				slog.String("namespace", ns.Name.String()))

			return 0, true, nil
		}

		return 0, false, err
	}

	return int64(len(ids)), false, nil
}

// batchEntry returns the audit entry of one batch of the namespace. The
// store sets the change pruned with the count of the batch in the
// transaction of the delete.
func (p *recordPruner) batchEntry(ctx context.Context, ns namespace.Namespace, plan prunePlan) audit.Entry {
	return audit.Entry{
		At: p.now().UTC(), Namespace: ns.Name, Subject: history.ServerSubject,
		IDPSubject: "", TokenID: "",
		Action: decisionRecordPruneAction, Object: decisionRecordPruneObject, Version: "",
		ValuePath: "", ValueCount: nil,
		Changes: []audit.Change{
			{Key: "namespace", Old: nil, New: ns.Name.String(), Layer: "", TakesEffect: ""},
		},
		SourceIP: "", UserAgent: "",
		Channel:   audit.ChannelFrom(ctx),
		Kind:      audit.KindChange,
		Outcome:   audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		PrincipalKind: audit.PrincipalKindService,
		JobID:         "",
		Reason:        plan.reason,
		Origin:        nil,
	}
}
