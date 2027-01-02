package dustpan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/localusersvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/stack"
)

// DurableStore keeps the durable operations, the job schedules and the
// heartbeats of the workers. Both SQL adapters serve it from the same
// database connection as the other ports.
type DurableStore interface {
	durable.Store
	durable.ScheduleStore
	durable.HeartbeatStore
}

// WithDurableStore sets the store of the durable job schedules. With it the
// server runs each job on a schedule, so one instance runs each job per tick.
// Without it the server runs each job on a ticker on every instance.
func WithDurableStore(s DurableStore) Option {
	return func(o *settings) { o.durableStore = s }
}

// The names, kinds and version of the job schedules. The name and the kind
// of each job match, so the operation key names its schedule and its tick.
const (
	inactivityScheduleName = "inactivity-disable"
	expiryWarningName      = "token-expiry-warning"
	tokenWarningInterval   = time.Hour
	lastAdminWarningName   = "last-site-administrator-warning"
	// lastAdminWarningInterval is much shorter than the warning period, so a
	// person has most of the period left.
	lastAdminWarningInterval = 5 * time.Minute
	deletedScheduleName      = "deleted-sweep"
	signInPruneScheduleName  = "signin-prune"
	idempotencyScheduleName  = "idempotency-sweep"
	auditChainScheduleName   = "audit-chain-check"
	// nameLockPruneScheduleName is the schedule of the prune of the counts
	// of the lockout by name.
	nameLockPruneScheduleName = "name-lock-prune"

	jobScheduleVersion = 1
)

// jobStepName is the only step of each job schedule. Each step runs its job
// body once and records no result.
const jobStepName = "run"

const (
	kindInactivity       durable.Kind = inactivityScheduleName
	kindTokenWarning     durable.Kind = expiryWarningName
	kindLastAdminWarning durable.Kind = lastAdminWarningName
	kindDeleted          durable.Kind = deletedScheduleName
	kindSignInPrune      durable.Kind = signInPruneScheduleName
	kindIdempotency      durable.Kind = idempotencyScheduleName
	kindAuditChain       durable.Kind = auditChainScheduleName

	kindNameLockPrune durable.Kind = nameLockPruneScheduleName
)

// servicePruneSchedules returns the schedules that prune the data of the
// services of the server: the inactivity of sessions, the deleted units, the
// used sign-in responses and the idempotency keys. Each one is left out when its
// service is nil.
func (s *Server) servicePruneSchedules() []durable.ScheduleSpec {
	var specs []durable.ScheduleSpec

	if s.tokens != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: inactivityScheduleName, Kind: kindInactivity, Version: jobScheduleVersion,
			Interval: s.inactivityEvery, Input: nil,
		})
	}

	if s.tokenWarnings != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: expiryWarningName, Kind: kindTokenWarning, Version: jobScheduleVersion,
			Interval: tokenWarningInterval, Input: nil,
		})
	}

	if s.lastAdminWarnings != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: lastAdminWarningName, Kind: kindLastAdminWarning, Version: jobScheduleVersion,
			Interval: lastAdminWarningInterval, Input: nil,
		})
	}

	if s.deleted != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: deletedScheduleName, Kind: kindDeleted, Version: jobScheduleVersion,
			Interval: s.deletedEvery, Input: nil,
		})
	}

	if s.needsSignInPrune() {
		specs = append(specs, durable.ScheduleSpec{
			Name: signInPruneScheduleName, Kind: kindSignInPrune, Version: jobScheduleVersion,
			Interval: s.signInPruneEvery, Input: nil,
		})
	}

	if s.idempotency != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: idempotencyScheduleName, Kind: kindIdempotency, Version: jobScheduleVersion,
			Interval: s.idempotencyEvery, Input: nil,
		})
	}

	return specs
}

// jobSchedules returns the schedule of each job that s runs, with its
// interval. A job without its service is left out.
func (s *Server) jobSchedules() []durable.ScheduleSpec {
	specs := s.servicePruneSchedules()

	if s.chain != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: auditChainScheduleName, Kind: kindAuditChain, Version: jobScheduleVersion,
			Interval: s.auditChainPeriod(), Input: nil,
		})
	}

	if s.recordPrune != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: decisionRecordPruneScheduleName, Kind: kindDecisionRecordPrune, Version: jobScheduleVersion,
			Interval: s.recordPrunePeriod(), Input: nil,
		})
	}

	if s.holdSweep != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: holdSweepName, Kind: kindHoldSweep, Version: jobScheduleVersion,
			Interval: job.ReconcileInterval, Input: nil,
		})
	}

	if s.reconciler != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: job.ReconcileName, Kind: job.KindReconcile, Version: job.ReconcileVersion,
			Interval: job.ReconcileInterval, Input: nil,
		})
	}

	if s.nameLocks.locks != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: nameLockPruneScheduleName, Kind: kindNameLockPrune, Version: jobScheduleVersion,
			Interval: localusersvc.Prune().Interval, Input: nil,
		})
	}

	if s.artifactSweeper != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: job.ArtifactSweepName, Kind: job.KindArtifactSweep, Version: job.ArtifactSweepVersion,
			Interval: job.ArtifactSweepInterval, Input: nil,
		})
	}

	specs = append(specs, s.sourceSweepSchedule()...)

	if s.supersededSweeper != nil {
		specs = append(specs, durable.ScheduleSpec{
			Name: stack.SupersededSweepName, Kind: stack.KindSupersededSweep, Version: stack.SupersededSweepVersion,
			Interval: stack.SupersededSweepInterval, Input: nil,
		})
	}

	specs = append(specs, s.registrySweepSchedule()...)
	specs = append(specs, s.claimSweepSchedule()...)
	specs = append(specs, s.profilePurgeSchedule()...)
	specs = append(specs, s.itemKeyCleanupSchedule()...)
	specs = append(specs, s.changeOrderSchedule()...)
	specs = append(specs, s.grantExpirySchedule()...)
	specs = append(specs, s.historyExpirySchedule()...)
	specs = append(specs, s.lockWatchSchedule()...)

	return append(specs, s.issuerRotateSchedule()...)
}

// warningKinds returns the runner kinds of the jobs that warn before an expiry.
func (s *Server) warningKinds() []durable.KindSpec {
	var kinds []durable.KindSpec

	if s.tokenWarnings != nil {
		kinds = append(kinds, s.tokenWarningKind())
	}

	if s.lastAdminWarnings != nil {
		kinds = append(kinds, s.lastAdminWarningKind())
	}

	return kinds
}

// needsSignInPrune keeps the schedule and its runner in sync when either
// used tickets or enrollment codes need pruning.
func (s *Server) needsSignInPrune() bool {
	return s.usedTickets != nil || s.enrollmentCodes != nil
}

// jobKinds returns the runner kinds of the jobs that s runs. Each step runs
// its job body once and records no result.
func (s *Server) jobKinds() []durable.KindSpec {
	var kinds []durable.KindSpec

	if s.tokens != nil {
		kinds = append(kinds, jobKind(kindInactivity, s.sweepOnce))
	}

	kinds = append(kinds, s.warningKinds()...)

	if s.deleted != nil {
		kinds = append(kinds, jobKind(kindDeleted, s.sweepDeletedOnce))
	}

	kinds = append(kinds, s.expirySweepKinds()...)

	if s.needsSignInPrune() {
		kinds = append(kinds, jobKind(kindSignInPrune, s.pruneUsedTicketsOnce))
	}

	if s.idempotency != nil {
		kinds = append(kinds, jobKind(kindIdempotency, s.sweepIdempotencyOnce))
	}

	if s.chain != nil {
		kinds = append(kinds, jobKind(kindAuditChain, s.chain.check))
	}

	if s.holdSweep != nil {
		kinds = append(kinds, s.holdSweep.kind())
	}

	if s.reconciler != nil {
		kinds = append(kinds, s.reconcileKind())
	}

	if s.nameLocks.locks != nil {
		kinds = append(kinds, s.nameLockPruneKind())
	}

	if s.recordPrune != nil {
		kinds = append(kinds, s.decisionRecordPruneKind())
	}

	if s.artifactSweeper != nil {
		kinds = append(kinds, s.artifactSweepKind())
	}

	kinds = append(kinds, s.sourceSweepKind()...)

	if s.supersededSweeper != nil {
		kinds = append(kinds, s.supersededSweepKind())
	}

	kinds = append(kinds, s.registrySweepKind()...)
	kinds = append(kinds, s.profilePurgeKind()...)
	kinds = append(kinds, s.itemKeyCleanupKind()...)
	kinds = append(kinds, s.changeOrderReconcileKind()...)
	kinds = append(kinds, s.historyExpiryKind()...)
	kinds = append(kinds, s.lockWatchKind()...)

	return append(kinds, s.issuerRotateKindSpec()...)
}

// expirySweepKinds returns the runner kinds of the sweeps that end the claims
// and the grants whose time passed.
func (s *Server) expirySweepKinds() []durable.KindSpec {
	var kinds []durable.KindSpec

	if s.claimSweeper != nil {
		kinds = append(kinds, jobKind(kindClaimSweep, s.claimSweeper.sweepOnce))
	}

	if s.grantExpiry != nil {
		kinds = append(kinds, jobKind(kindGrantExpiry, s.grantExpiry.sweepOnce))
	}

	return kinds
}

// reconcileKind returns the runner kind of the reconcile schedule. Its step
// returns the error of a run, so the runner counts a failed run as a failed
// attempt, and it defers a run in maintenance mode: the writes of the reconcile
// wait, as for the other jobs. A job that one run could not change is not an
// error of the run. It is in the log and in the result.
func (s *Server) reconcileKind() durable.KindSpec {
	return durable.KindSpec{
		Kind:       job.KindReconcile,
		Version:    job.ReconcileVersion,
		MinVersion: job.ReconcileVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				_, err := s.reconciler.Reconcile(ctx)
				if err != nil {
					return nil, fmt.Errorf("job reconcile: %w", err)
				}

				return nil, nil
			}},
		},
		EndStuck: nil,
	}
}

// artifactSweepKind returns the runner kind of the schedule of the artifact
// sweep. Its step returns the error of a run, so the runner counts a failed
// run as a failed attempt. The output of the step is the result of the run in
// JSON: its counts and the keys that it deleted. The sweep also appends one
// audit entry for each run, and the step writes one log line.
func (s *Server) artifactSweepKind() durable.KindSpec {
	return durable.KindSpec{
		Kind:       job.KindArtifactSweep,
		Version:    job.ArtifactSweepVersion,
		MinVersion: job.ArtifactSweepVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				res, err := s.artifactSweeper.Sweep(ctx)
				if err != nil {
					return nil, fmt.Errorf("job artifact sweep: %w", err)
				}

				s.logger.InfoContext(ctx, "job artifact sweep: deleted the blobs that no row names",
					slog.Int("jobs", res.Jobs), slog.Int("deleted", res.Deleted),
					slog.Int("unknown", res.Unknown), slog.Int("failed", res.Failed), slog.Bool("held", res.Held),
					slog.String("skipped", res.Skipped))

				// The output of the step is the record of the run: the counts
				// and the deleted keys.
				out, err := json.Marshal(res)
				if err != nil {
					return nil, fmt.Errorf("job artifact sweep: encode the result: %w", err)
				}

				return out, nil
			}},
		},
		EndStuck: nil,
	}
}

// supersededSweeper is the sweep of the marked checkpoint blobs that a later
// save replaced.
type supersededSweeper interface {
	// SweepSuperseded deletes the marked checkpoint blobs that no row names.
	// It returns the counts of the run so far with an error when the run stops
	// before it ends.
	SweepSuperseded(ctx context.Context) (stack.SupersededSweepResult, error)
}

// supersededSweepKind returns the runner kind of the schedule of the sweep of
// superseded checkpoint blobs. Its step returns the error of a run, so the
// runner counts a failed run as a failed attempt. The output of the step is
// the result of the run in JSON: its counts. The step writes one log line: an
// info line when the run ends, and a warning line with the counts of what the
// run did when it stops with an error.
func (s *Server) supersededSweepKind() durable.KindSpec {
	return durable.KindSpec{
		Kind:       stack.KindSupersededSweep,
		Version:    stack.SupersededSweepVersion,
		MinVersion: stack.SupersededSweepVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				res, err := s.supersededSweeper.SweepSuperseded(ctx)
				if err != nil {
					s.logger.WarnContext(ctx, "superseded checkpoint sweep: stopped with an error",
						slog.String("error", err.Error()),
						slog.Int("deleted", res.Deleted), slog.Int64("deleted_bytes", res.DeletedBytes),
						slog.Int("kept", res.Kept), slog.Int("failed", res.Failed))

					return nil, fmt.Errorf("superseded checkpoint sweep: %w", err)
				}

				s.logger.InfoContext(ctx, "superseded checkpoint sweep: deleted the marked blobs that no row names",
					slog.Int("deleted", res.Deleted), slog.Int64("deleted_bytes", res.DeletedBytes),
					slog.Int("kept", res.Kept), slog.Int("failed", res.Failed))

				out, err := json.Marshal(res)
				if err != nil {
					return nil, fmt.Errorf("superseded checkpoint sweep: encode the result: %w", err)
				}

				return out, nil
			}},
		},
		EndStuck: nil,
	}
}

// nameLockPruneKind returns the runner kind of the schedule of the prune of
// the name counts. Its step returns the error of a run, so the runner counts
// a failed run as a failed attempt. The store appends one audit entry for
// each batch, in the transaction of the delete, with the count that it
// deleted. The output of the step is the result of the run in JSON, and the
// step writes one log line.
func (s *Server) nameLockPruneKind() durable.KindSpec {
	return durable.KindSpec{
		Kind:       kindNameLockPrune,
		Version:    jobScheduleVersion,
		MinVersion: jobScheduleVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				res, err := localusersvc.PruneLocks(ctx, localusersvc.PruneConfig{
					Principal: s.nameLocks.principal, Authorizer: s.nameLocks.authz, Audit: s.nameLocks.audit,
					Locks: s.nameLocks.locks, Clock: localusersvc.NewPruneClock(s.now),
				})
				if err != nil {
					// The batches before the error are deleted and have audit entries.
					s.logger.ErrorContext(ctx, "name lock prune: a batch failed",
						slog.Int64("deleted", res.Deleted), slog.Int("batches", res.Batches),
						slog.String("stop_reason", res.StopReason), slog.Any("error", err))

					return nil, fmt.Errorf("name lock prune: %w", err)
				}

				s.logger.InfoContext(ctx, "name lock prune: deleted the counts past their age",
					slog.Int64("deleted", res.Deleted), slog.Int64("age_seconds", res.AgeSeconds),
					slog.Int("max_rows", res.MaxRows), slog.Int("batches", res.Batches),
					slog.String("stop_reason", res.StopReason))

				out, err := json.Marshal(res)
				if err != nil {
					return nil, fmt.Errorf("name lock prune: encode the result: %w", err)
				}

				return out, nil
			}},
		},
		EndStuck: nil,
	}
}

// recordPrunePeriod returns the period of the decision record prune.
func (s *Server) recordPrunePeriod() time.Duration {
	if s.recordPruneEvery > 0 {
		return s.recordPruneEvery
	}

	return decisionRecordPruneEvery
}

// decisionRecordPruneKind returns the runner kind of the decision record
// prune. Its step returns the error of a run, so the runner counts a failed
// run as a failed attempt, and its output is the result of the run in JSON.
// The run logs its own summary with its stop reason.
func (s *Server) decisionRecordPruneKind() durable.KindSpec {
	return durable.KindSpec{
		Kind:       kindDecisionRecordPrune,
		Version:    jobScheduleVersion,
		MinVersion: jobScheduleVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				res, err := s.recordPrune.run(ctx)
				if err != nil {
					return nil, fmt.Errorf("decision record prune: %w", err)
				}

				out, err := json.Marshal(res)
				if err != nil {
					return nil, fmt.Errorf("decision record prune: encode the result: %w", err)
				}

				return out, nil
			}},
		},
		EndStuck: nil,
	}
}

// nameLockPrune holds the counts of the lockout by name that the schedule
// name-lock-prune prunes. A nil counter runs no prune. The prune acts as
// principal, the principal of the purpose name-lock-prune, and asks authz
// before each run. A refusal goes to audit.
type nameLockPrune struct {
	locks     authgate.NameLockCounter
	authz     identity.Authorizer
	audit     audit.ServerStore
	principal identity.Principal
}

// nameLocksOf returns the counts of the lockout by name of the store of cfg,
// with the principal of the prune and the authorizer chain of cfg. A store
// that keeps no such counts gives a nil counter, and the server runs no prune
// of them. The caller sets cfg.authorizer before it calls nameLocksOf; a
// missing authorizer, audit store or purpose makes each run fail closed.
func nameLocksOf(cfg *settings) nameLockPrune {
	var none nameLockPrune

	locks, ok := cfg.namespaceStore.(authgate.NameLockCounter)
	if !ok {
		return none
	}

	// A store that keeps the counts keeps the audit scope of the installation
	// too, and the purpose is in the closed list. If one is missing, the run
	// gets no principal and no audit port, fails closed with an error that the
	// step logs, and prunes nothing.
	prunePrincipal, entries, err := housekeepingSweepOf(cfg, nameLockPruneScheduleName)
	if err != nil {
		none.locks, none.authz = locks, cfg.authorizer

		return none
	}

	return nameLockPrune{locks: locks, authz: cfg.authorizer, audit: entries, principal: prunePrincipal}
}

// jobKind returns the runner kind of a job with one step that runs body.
func jobKind(kind durable.Kind, body func(context.Context)) durable.KindSpec {
	return durable.KindSpec{
		Kind:       kind,
		Version:    jobScheduleVersion,
		MinVersion: jobScheduleVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				body(ctx)

				return nil, nil
			}},
		},
		EndStuck: nil,
	}
}

// jobPollShare is the part of the shortest schedule interval between two
// empty claims of the job runner: five polls fit in one tick.
const jobPollShare = 5

// jobPollEvery is how often the job runner asks for work after an empty
// claim when a schedule ticks faster than the default poll: a fifth of the
// shortest schedule interval, capped at the default poll. A fast test with
// short intervals claims each tick, while an hourly production schedule
// still polls at the default.
func jobPollEvery(specs []durable.ScheduleSpec) time.Duration {
	shortest := time.Duration(0)

	for _, spec := range specs {
		if shortest == 0 || spec.Interval < shortest {
			shortest = spec.Interval
		}
	}

	if shortest <= 0 {
		return 0
	}

	if poll := shortest / jobPollShare; poll < durable.DefaultPollEvery {
		return max(poll, time.Millisecond)
	}

	return 0
}

// newJobRunner builds the scheduler and the runner of the job schedules of
// s. It returns nil, nil when s runs no job. The runner runs one operation
// at a time, so the jobs never overlap on one instance.
func (s *Server) newJobRunner() (*durable.Scheduler, *durable.Runner, error) {
	specs := s.jobSchedules()
	if len(specs) == 0 {
		return nil, nil, nil
	}

	scheduler, err := durable.NewScheduler(durable.SchedulerConfig{
		Store:         s.tracked(),
		Schedules:     specs,
		Owner:         s.durableOwner,
		MaxFirstDelay: 0,
		ErrorBackoff:  durable.Backoff{Base: 0, Max: 0},
		Logger:        s.logger,
		Rand:          nil,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("job scheduler: %w", err)
	}

	runner, err := durable.NewRunner(durable.RunnerConfig{
		Store:                s.tracked(),
		Owner:                s.durableOwner,
		Kinds:                s.jobKinds(),
		Lease:                s.leaseSetting(),
		RenewEvery:           0,
		PollEvery:            jobPollEvery(specs),
		MaxAttempts:          0,
		ExpiryLimit:          0,
		DeadlineReleaseLimit: 0,
		Backoff:              durable.Backoff{Base: 0, Max: 0},
		ClaimBackoff:         durable.Backoff{Base: 0, Max: 0},
		WriteTimeout:         0,
		// Maintenance mode refuses the checked writes of a job. The operation
		// waits, and the wait counts no attempt.
		Deferred:           func(err error) bool { return errors.Is(err, maintenance.ErrInMaintenance) },
		StopOnRenewalError: false,
		Logger:             s.logger,
		Rand:               nil,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("job runner: %w", err)
	}

	return scheduler, runner, nil
}

// leaseSetting returns the configured lease period, or 0 for the default.
func (s *Server) leaseSetting() time.Duration {
	if s.watch == nil {
		return 0
	}

	return s.watch.lease
}

// tracked returns the durable store with the claim recorder around it.
//
//nolint:ireturn // The scheduler and the runner take the port.
func (s *Server) tracked() DurableStore {
	if s.watch == nil {
		return s.durable
	}

	return trackingStore{DurableStore: s.durable, watch: s.watch}
}

// startSweeps starts the background sweeps on ctx: the durable job schedules
// with a durable store, else one ticker per job on this instance. It reports
// the job runner error, if any.
func (s *Server) startSweeps(ctx context.Context, sweeps *sync.WaitGroup) error {
	if s.durable == nil {
		sweeps.Go(func() { s.sweepInactive(ctx) })
		sweeps.Go(func() { s.sweepDeleted(ctx) })
		sweeps.Go(func() { s.sweepClaims(ctx) })
		sweeps.Go(func() { s.pruneUsedTickets(ctx) })
		sweeps.Go(func() { s.sweepIdempotency(ctx) })
		sweeps.Go(func() { s.sweepProfileSessions(ctx) })

		return nil
	}

	return s.startDurableSweeps(ctx, sweeps)
}

// startDurableSweeps logs the deleted units due at the start, as the ticker
// loop did, then starts the scheduler and the runner of the job schedules.
func (s *Server) startDurableSweeps(ctx context.Context, sweeps *sync.WaitGroup) error {
	if s.deleted != nil {
		s.deleted.logDue(ctx)
	}

	if err := s.startWriteBack(ctx, sweeps); err != nil {
		return err
	}

	scheduler, runner, err := s.newJobRunner()
	if err != nil {
		return err
	}

	if scheduler == nil {
		return nil
	}

	sweeps.Go(func() { scheduler.Run(ctx) })
	sweeps.Go(func() { runner.Run(ctx) })

	return nil
}
