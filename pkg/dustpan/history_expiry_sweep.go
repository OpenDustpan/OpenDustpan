package dustpan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/internal/jobexpiry"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// The schedule of the end of the retention period of plans and job logs.
const (
	// historyExpiryScheduleName is the name and the kind of the schedule.
	historyExpiryScheduleName = "history-expire"
	// historyExpiryPurpose is the name of the housekeeping purpose of the sweep.
	historyExpiryPurpose = "history-retention"
	// historyExpiryEvery is the period of the sweep. The shortest retention
	// period is 24 hours, so an item stays at most a small part of it too long.
	historyExpiryEvery = 10 * time.Minute
	// historyExpiryMaxPerRun bounds the items that one run tries to redact, over all
	// namespaces. The next run goes on after them.
	historyExpiryMaxPerRun = 1000
	// historyExpiryPage is the number of items that one read lists.
	historyExpiryPage = 100
	// historyExpiryMaxDenied is the number of units of one namespace that may refuse
	// a run before the run leaves the namespace. It bounds the denied audit entries.
	historyExpiryMaxDenied = 10
)

const kindHistoryExpiry = historyExpiryScheduleName

// expiredRecords reads the stored plan or log version of an expired item. The
// record store of the jobs is one.
type expiredRecords interface {
	Plan(ctx context.Context, ns namespace.Name, plan string) (job.ArtifactRecord, error)
	Log(ctx context.Context, ns namespace.Name, version string) (job.ArtifactRecord, error)
}

// itemExpirer redacts one item at the end of its retention period.
// history.Expirer is one.
type itemExpirer interface {
	Expire(
		ctx context.Context, unit identity.Object, r history.Redaction, targets []string, fence namespace.Fence,
	) (history.Redaction, error)
}

// historyExpirySweeper redacts the plans and the versions of job logs whose
// retention period ended, in each namespace. Each redaction is one transaction
// with one audit entry, which the expirer writes as the principal of the purpose
// history-retention.
type historyExpirySweeper struct {
	expired    jobexpiry.Store
	records    expiredRecords
	expirer    itemExpirer
	namespaces claimNamespaces
	now        func() time.Time
	logger     *slog.Logger
	// maxPerRun is the most items that one run tries to redact.
	maxPerRun int
	// every is the period of the sweep.
	every time.Duration
	// cursor counts the runs, so that each run starts at another namespace.
	cursor atomic.Int64
	// mu guards places. A run holds it, so that two runs do not share a place.
	mu sync.Mutex
	// places holds the last item that a run tried, for a list that no run finished.
	// The next run goes on after it, so that items that fail do not stop the others.
	// A new process starts at the first item again.
	places map[historyExpiryList]jobexpiry.Item
}

// historyExpiryList names the list of the expired items of one kind in a namespace.
type historyExpiryList struct {
	namespace namespace.Name
	kind      secret.ItemKind
}

// historyExpiryRun is one run in one namespace.
type historyExpiryRun struct {
	now time.Time
	ns  *namespace.Namespace
	// res counts over all namespaces of the run.
	res *historyExpiryResult
	// denied holds the IDs of the units that refused the principal in this run.
	denied map[string]struct{}
	// kinds are the kinds of the items, in the order of this run.
	kinds []secret.ItemKind
}

// historyExpiryResult is the record of one run: the output of its step.
type historyExpiryResult struct {
	// Plans and Logs count the plans and the log versions that the run redacted.
	Plans int `json:"plans"`
	Logs  int `json:"logs"`
	// Skipped counts the items that the rules of the job model keep for now, and
	// Failed the items and the namespaces that met an error or a denial.
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`
}

// newHistoryExpirySweeper returns the sweeper of the server, or nil when the
// server lacks a port that it needs. It answers ErrMissingOption when the purpose
// of the sweep is not in the closed list: no sweep runs without its principal.
func newHistoryExpirySweeper(cfg *settings, svc services) (*historyExpirySweeper, error) {
	var none *historyExpirySweeper

	expired, hasExpired := cfg.jobStore.(jobexpiry.Store)
	records, hasRecords := cfg.jobStore.(job.RecordStore)

	if !hasExpired || !hasRecords || svc.namespaces == nil || cfg.authorizer == nil {
		return none, nil
	}

	redactor, ok, err := newJobArtifactStore(svc, cfg)
	if err != nil || !ok {
		return nil, err
	}

	housekeeper, err := housekeepingPrincipalOf(historyExpiryPurpose)
	if err != nil {
		return nil, err
	}

	denials, err := auditStoreOf(cfg)
	if err != nil {
		return nil, fmt.Errorf("history expiry sweep: %w", err)
	}

	expirer, err := history.NewExpirer(history.ExpirerConfig{
		Redactor: redactor, Housekeeping: housekeeper, Authorizer: cfg.authorizer, Denials: denials, Now: cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("history expiry sweep: %w", err)
	}

	return &historyExpirySweeper{
		expired: expired, records: records, expirer: expirer, namespaces: svc.namespaces, now: cfg.now,
		logger: cfg.logger, maxPerRun: historyExpiryMaxPerRun, every: historyExpiryEvery, cursor: atomic.Int64{},
		mu: sync.Mutex{}, places: map[historyExpiryList]jobexpiry.Item{},
	}, nil
}

// historyExpirySchedule returns the schedule of the sweep, or none when the
// server has no sweeper.
func (s *Server) historyExpirySchedule() []durable.ScheduleSpec {
	if s.historyExpiry == nil {
		return nil
	}

	return []durable.ScheduleSpec{{
		Name: historyExpiryScheduleName, Kind: kindHistoryExpiry, Version: jobScheduleVersion,
		Interval: s.historyExpiry.every, Input: nil,
	}}
}

// historyExpiryKind returns the runner kind of the sweep, or none when the server
// has no sweeper. The output of its step is the result of the run in JSON.
func (s *Server) historyExpiryKind() []durable.KindSpec {
	if s.historyExpiry == nil {
		return nil
	}

	return []durable.KindSpec{{
		Kind: kindHistoryExpiry, Version: jobScheduleVersion, MinVersion: jobScheduleVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				res, err := s.historyExpiry.sweepOnce(ctx)
				if err != nil {
					return nil, err
				}

				out, err := json.Marshal(res)
				if err != nil {
					return nil, fmt.Errorf("history expiry: encode the result: %w", err)
				}

				return out, nil
			}},
		},
		EndStuck: nil,
	}}
}

// sweepOnce redacts the items whose retention period ended, in each namespace,
// until it has tried maxPerRun items. A failure of one item or one namespace
// is logged without the error text, which may hold driver detail, and the sweep
// goes on; the next run tries again.
func (h *historyExpirySweeper) sweepOnce(ctx context.Context) (historyExpiryResult, error) {
	var res historyExpiryResult

	h.mu.Lock()
	defer h.mu.Unlock()

	list, err := h.namespaces.List(ctx)
	if err != nil {
		return res, fmt.Errorf("history expiry: list the namespaces: %w", err)
	}

	if len(list) == 0 {
		return res, nil
	}

	// Each run starts at the next namespace of the list, so that a namespace with
	// many items cannot use the whole budget of every run.
	run := h.cursor.Add(1) - 1
	start := int(run % int64(len(list)))

	// The kind that goes first changes after each round of the namespaces. So neither
	// kind can use the bound or the refusals of every run before the other kind.
	kinds := []secret.ItemKind{secret.ItemKindPlan, secret.ItemKindJobLog}
	if (run/int64(len(list)))%int64(len(kinds)) == 1 {
		slices.Reverse(kinds)
	}

	now := h.now().UTC()

	for k := range list {
		h.sweepNamespace(ctx, &historyExpiryRun{
			now: now, ns: &list[(start+k)%len(list)], res: &res, denied: map[string]struct{}{},
			kinds: kinds,
		})

		if ctx.Err() != nil {
			return res, fmt.Errorf("history expiry: %w", ctx.Err())
		}
	}

	if res != (historyExpiryResult{Plans: 0, Logs: 0, Skipped: 0, Failed: 0}) {
		h.logger.InfoContext(ctx, "redacted the plans and the job logs whose retention period ended",
			slog.Int("plans", res.Plans), slog.Int("logs", res.Logs), slog.Int("skipped", res.Skipped),
			slog.Int("failed", res.Failed))
	}

	return res, nil
}

// tried returns the number of items that the run tried.
func (r *historyExpiryResult) tried() int { return r.Plans + r.Logs + r.Skipped + r.Failed }

// sweepNamespace redacts the expired plans and the expired log versions of the
// namespace of run.
func (h *historyExpirySweeper) sweepNamespace(ctx context.Context, run *historyExpiryRun) {
	for _, kind := range run.kinds {
		if err := h.sweepKind(ctx, run, kind); err != nil {
			run.res.Failed++

			if !errors.Is(ctx.Err(), context.Canceled) {
				h.logger.WarnContext(ctx, "history expiry stopped in a namespace",
					slog.String("namespace", run.ns.Name.String()),
					slog.Bool("denied", errors.Is(err, identity.ErrDenied)))
			}

			// The cause holds for the other kind too: a stale fence, a canceled run, a
			// list that failed or too many units that refused the principal.
			return
		}
	}
}

// sweepKind redacts the expired items of one kind in the namespace of run, from the
// place where the last run stopped. It returns an error that ends the run for the
// namespace.
func (h *historyExpirySweeper) sweepKind(ctx context.Context, run *historyExpiryRun, kind secret.ItemKind) error {
	place := historyExpiryList{namespace: run.ns.Name, kind: kind}
	q := jobexpiry.Query{
		Now: run.now, Namespace: run.ns.Name, Kind: kind, After: h.places[place], Limit: historyExpiryPage,
	}

	for {
		items, err := h.expired.ListExpired(ctx, q)
		if err != nil {
			return fmt.Errorf("list the expired items: %w", err)
		}

		full, err := h.expirePage(ctx, run, place, items)
		if full || err != nil {
			return err
		}

		if len(items) < q.Limit {
			delete(h.places, place)

			return nil
		}

		q.After = items[len(items)-1]
	}
}

// expirePage redacts items of the list place and keeps the place after each of them. It
// returns true when the run reached its bound, and an error that ends the run for the
// namespace.
func (h *historyExpirySweeper) expirePage(
	ctx context.Context, run *historyExpiryRun, place historyExpiryList, items []jobexpiry.Item,
) (bool, error) {
	for _, item := range items {
		if run.res.tried() >= h.maxPerRun {
			return true, nil
		}

		err := h.expireItem(ctx, run, place.kind, item)
		// A denied item has its entry, so the next run goes on after it too.
		if err == nil || errors.Is(err, identity.ErrDenied) {
			h.places[place] = item
		}

		if err != nil {
			return false, err
		}
	}

	return false, nil
}

// expireItem redacts one item and counts it. It returns only an error that ends the
// run for the namespace.
func (h *historyExpirySweeper) expireItem(
	ctx context.Context, run *historyExpiryRun, kind secret.ItemKind, item jobexpiry.Item,
) error {
	err := h.redact(ctx, run, kind, item)

	switch {
	case err == nil && kind == secret.ItemKindPlan:
		run.res.Plans++
	case err == nil:
		run.res.Logs++
	case errors.Is(err, namespace.ErrFenced), ctx.Err() != nil, len(run.denied) > historyExpiryMaxDenied:
		return err
	case errors.Is(err, history.ErrInProgress), errors.Is(err, history.ErrRedacted):
		// The step still writes the log, or another run or a person was first.
		run.res.Skipped++
	case errors.Is(err, errUnitDenied):
		// The first refusal of the unit has the audit entry and the log line.
		run.res.Failed++
	default:
		run.res.Failed++

		h.logger.WarnContext(ctx, "could not redact an item whose retention period ended",
			slog.String("namespace", run.ns.Name.String()), slog.String("kind", string(kind)),
			slog.String("item", item.ID), slog.Bool("denied", errors.Is(err, identity.ErrDenied)))
	}

	return nil
}

// errUnitDenied is the refusal of an item whose unit refused the principal earlier in
// the same run.
var errUnitDenied = errors.New("the unit refused the housekeeping principal in this run")

// errNotExpired is the refusal of an item whose own record does not say that its
// retention period ended.
var errNotExpired = errors.New("the record of the item does not say that its retention period ended")

// redact reads the record of item and redacts the item.
func (h *historyExpirySweeper) redact(
	ctx context.Context, run *historyExpiryRun, kind secret.ItemKind, item jobexpiry.Item,
) error {
	var (
		rec     job.ArtifactRecord
		key     secret.ItemKeyID
		expires time.Time
		err     error
	)

	if kind == secret.ItemKindPlan {
		rec, err = h.records.Plan(ctx, run.ns.Name, item.ID)
		if err == nil && rec.Plan != nil {
			key, expires = rec.Plan.ItemKey, rec.Plan.ExpiresAt
		}
	} else {
		rec, err = h.records.Log(ctx, run.ns.Name, item.ID)
		if err == nil && rec.Log != nil {
			key, expires = rec.Log.ItemKey, rec.Log.ExpiresAt
		}
	}

	if err != nil {
		return fmt.Errorf("read the item: %w", err)
	}

	// Defense in depth: the list selects by a column of the lookup row. This check
	// of the record itself stays so that a wrong column, for example from a restored
	// backup, never redacts an item before its time. It does not rely on the store.
	if expires.IsZero() || expires.After(run.now) {
		return errNotExpired
	}

	// A grant can hold for some units of the namespace only. One denied entry for each
	// unit and run is enough.
	if _, denied := run.denied[rec.Unit.UnitID()]; denied {
		return errUnitDenied
	}

	unit := history.Unit{Namespace: rec.Unit.Namespace(), Tool: rec.Unit.Tool(), ID: rec.Unit.UnitID()}

	var r history.Redaction

	r.ID, r.ItemKey = history.NewRedactionID(), key
	r.Item = history.ItemRef{Unit: unit, Kind: kind, Item: item.ID}

	if _, err = h.expirer.Expire(ctx, rec.Unit, r, nil, run.ns.Fence()); err != nil {
		if errors.Is(err, identity.ErrDenied) {
			run.denied[rec.Unit.UnitID()] = struct{}{}
		}

		return fmt.Errorf("redact the item: %w", err)
	}

	return nil
}
