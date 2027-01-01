package jobstore

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

var _ changehold.Opener = (*Store)(nil)

// holdActor is the server principal for both paths that open a hold.
// An ordinary opening is an effect of an authorized phase end. The
// periodic sweep authorizes its own write before the transaction.
func holdActor() (identity.Principal, bool) {
	purpose, ok := principal.HousekeepingPurposeNamed("job-reconcile")

	return principal.Housekeeping(purpose), ok
}

// OpenExpiredHold implements changehold.Opener. Check the same grant as
// job.reconcile before taking the write fence. Inside it, match the exact
// unit that was authorized, even if its job is missing or damaged.
func (s *Store) OpenExpiredHold(
	ctx context.Context, in changehold.Opening, auth identity.Authorizer,
) (bool, error) {
	actor, ok := holdActor()
	if !ok || auth == nil {
		return false, identity.ErrDenied
	}

	unit := in.Unit
	if !unit.IsUnit() || unit.UnitID() != in.Candidate.Key.UnitID || unit.Tool() != in.Candidate.Tool ||
		unit.Namespace() != in.Fence.Namespace || in.Candidate.NamespaceID == "" {
		return false, changehold.ErrInvalid
	}

	if err := auth.Authorize(ctx, actor, identity.ActionJobReconcile, unit); err != nil {
		return false, fmt.Errorf("authorize change hold opening: %w", err)
	}

	var opened bool
	err := s.run.Write(ctx, in.Fence, func(tx Tx) error {
		var err error
		opened, err = openExpiredHold(ctx, tx, in, actor.Subject)

		return err
	})
	if err != nil {
		return false, fmt.Errorf("open expired change hold: %w", err)
	}

	return opened, nil
}

// openExpiredHold checks the lease under the operation lock. Only the winner
// of the conditional update appends the two records. No job body is required.
func openExpiredHold(ctx context.Context, tx Tx, in changehold.Opening, by string) (bool, error) {
	h, found, err := tx.HoldForOpening(ctx, in)
	if err != nil || !found {
		return false, err
	}

	if h == nil {
		return false, changehold.ErrInvalid
	}

	claim := durable.Claim{Operation: durable.ID(h.Operation), Token: h.Token, Owner: "", ExpiresAt: time.Time{}}
	if claimErr := tx.CheckClaim(ctx, claim); !errors.Is(claimErr, durable.ErrClaimLost) {
		return false, claimErr
	}

	now, err := tx.Now(ctx)
	if err != nil {
		return false, err
	}

	event := holdOpening{key: h.Key, unit: in.Unit, at: now, by: by, code: changehold.OpenLeaseEnded}

	return event.open(ctx, tx)
}

// holdOpening carries only the public fields of a hold. The claim token and
// any tool output stay out of both records.
type holdOpening struct {
	key  changehold.Key
	unit identity.Object
	at   time.Time
	by   string
	code changehold.OpenCode
}

// open writes both records in the transaction of the opening. A phase
// end and the sweep can see the same hold. Only one can open it.
func (e holdOpening) open(ctx context.Context, tx OpeningTx) (bool, error) {
	opened, err := tx.OpenHold(ctx, e.key, e.code, e.at)
	if err != nil || !opened {
		return false, err
	}

	if err := tx.AppendNotice(ctx, e.unit.Namespace(), e.notice()); err != nil {
		return false, err
	}

	if err := tx.AppendAudit(ctx, []audit.Entry{e.entry()}); err != nil {
		return false, err
	}

	return true, nil
}

// entry records why the server opened the hold.
func (e holdOpening) entry() audit.Entry {
	return audit.Entry{
		At: e.at, Namespace: e.unit.Namespace(), Subject: e.by, IDPSubject: "", TokenID: "",
		Action: string(identity.ActionJobReconcile), Object: e.unit.String(), Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: e.unit.UnitID(), PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: e.key.Job,
		Reason: "change-hold.open: " + string(e.code), Origin: nil,
	}
}

// notice identifies the opening by job, phase and cause across repeated scans.
func (e holdOpening) notice() notify.Notification {
	phase := strconv.Itoa(e.key.Phase)
	return notify.Notification{
		ID: ident.NewID(notify.IDPrefix), Type: notify.JobEndNotConfirmed, Scope: notify.Scope{},
		Object: e.unit.String(), ObjectID: e.unit.UnitID(), Subject: e.by, Agent: "", Severity: notify.SeverityCritical,
		Summary:    "The server could not confirm the end of job " + e.key.Job + " on " + e.unit.String() + ".",
		Links:      nil,
		Attributes: map[string]string{attrJobID: e.key.Job, "job.phase": phase, "hold.reason": string(e.code)},
		Recipients: nil, DedupeKey: e.key.Job + "/" + phase + "/" + string(e.key.Cause), At: e.at, Sequence: 0,
	}.Fit()
}
