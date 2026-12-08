package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The schedule of the end of the grants whose expiry passed.
const (
	// grantExpiryScheduleName is the name and the kind of the schedule.
	grantExpiryScheduleName = "grant-expire"
	// grantExpiryPurpose is the name of the housekeeping purpose of the sweep.
	grantExpiryPurpose = "grant-expiry"
	// grantExpiryEvery is the period of the sweep. A grant past its expiry gives
	// no access, because the authorizer drops it. The sweep only records the end
	// of the grant, within one period after its expiry.
	grantExpiryEvery = time.Minute
	// grantExpiryMaxPerRun bounds the grants that one run ends, over all
	// namespaces. The next run ends the rest.
	grantExpiryMaxPerRun = 500
	// grantExpiryReason is the reason of the entry of each run.
	grantExpiryReason = "the expiry of the grants passed"
)

const kindGrantExpiry = grantExpiryScheduleName

// grantExpirySweeper ends the grants whose expiry passed, in each namespace.
// Each call of the port ends the grants of one namespace in one transaction
// with one audit entry. A call that ends no grant writes no entry.
type grantExpirySweeper struct {
	expirer    access.GrantExpirer
	namespaces claimNamespaces
	// subject is the subject of the housekeeping principal of the sweep. It
	// is the revoked_by of each grant that the sweep ends.
	subject string
	now     func() time.Time
	logger  *slog.Logger
	// maxPerRun is the most grants that one run ends.
	maxPerRun int
	// every is the period of the sweep.
	every time.Duration
	// cursor counts the runs, so that each run starts at another namespace.
	cursor atomic.Int64
}

// newGrantExpirySweeper returns the sweeper of the server, or nil when the
// namespace store does not end grants or the server keeps no namespaces. It
// answers ErrMissingOption when the purpose of the sweep is not in the closed
// list: no sweep runs without its principal.
func newGrantExpirySweeper(cfg *settings, svc services) (*grantExpirySweeper, error) {
	housekeeper, err := housekeepingPrincipalOf(grantExpiryPurpose)

	expirer, ok := cfg.namespaceStore.(access.GrantExpirer)
	if err != nil || !ok || svc.namespaces == nil {
		return nil, err
	}

	return &grantExpirySweeper{
		expirer: expirer, namespaces: svc.namespaces, subject: housekeeper.Subject,
		now: cfg.now, logger: cfg.logger, maxPerRun: grantExpiryMaxPerRun, every: grantExpiryEvery,
		cursor: atomic.Int64{},
	}, nil
}

// grantExpirySchedule returns the schedule of the end of expired grants, or
// none when the server has no sweeper.
func (s *Server) grantExpirySchedule() []durable.ScheduleSpec {
	if s.grantExpiry == nil {
		return nil
	}

	return []durable.ScheduleSpec{{
		Name: grantExpiryScheduleName, Kind: kindGrantExpiry, Version: jobScheduleVersion,
		Interval: s.grantExpiry.every, Input: nil,
	}}
}

// entry returns the audit entry of one call in the namespace ns. The subject
// is the housekeeping principal of the purpose grant-expiry.
func (g *grantExpirySweeper) entry(ns namespace.Name, at time.Time) audit.Entry {
	return audit.Entry{
		At: at, Namespace: ns, Subject: g.subject, IDPSubject: "", TokenID: "",
		Action: string(identity.ActionNamespaceManageAccess), Object: identity.NamespaceObject(ns).String(),
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason: grantExpiryReason, PrincipalKind: audit.PrincipalKindService, JobID: "", Origin: nil,
	}
}

// sweepOnce ends the grants whose expiry passed, in each namespace, until it
// has ended maxPerRun grants. A failure of one namespace is logged without the
// error text, which may hold driver detail, and the sweep goes on; the next run
// tries again.
func (g *grantExpirySweeper) sweepOnce(ctx context.Context) {
	list, err := g.namespaces.List(ctx)
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
			g.logger.WarnContext(ctx, "grant expiry could not list the namespaces")
		}

		return
	}

	if len(list) == 0 {
		return
	}

	now := g.now().UTC()
	budget, ended := g.maxPerRun, 0

	// Each run starts at the next namespace of the list, so that a namespace
	// with many grants cannot use the whole budget of every run and starve the
	// namespaces after it.
	start := int((g.cursor.Add(1) - 1) % int64(len(list)))

	for k := range list {
		if budget <= 0 {
			break
		}

		ns := list[(start+k)%len(list)]

		ids, expErr := g.expirer.ExpireGrants(ctx, ns.Fence(), now, budget, g.entry(ns.Name, now))
		if expErr != nil && !errors.Is(ctx.Err(), context.Canceled) {
			g.logger.WarnContext(ctx, "grant expiry failed in a namespace", slog.String("namespace", ns.Name.String()))
		}

		budget -= len(ids)
		ended += len(ids)
	}

	if ended > 0 {
		g.logger.InfoContext(ctx, "ended the grants whose expiry passed", slog.Int("grants", ended))
	}
}
