package changehold

import (
	"context"
	"maps"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// UnlockAction distinguishes a hold release from a forced unlock that
// preserves every hold. The zero value permits neither.
type UnlockAction uint8

// The permitted decisions of a reasoned force-unlock on a held workspace.
const (
	NoUnlock UnlockAction = iota
	ReleaseHolds
	RemoveOtherLock
)

// CheckHeldUnlock classifies the lock against the stored jobs, never the
// caller's list. It requires the caller's exact list to end any hold.
// The caller must separately authorize the person and check live claims.
func (r ReleaseRequest) CheckHeldUnlock(w *workspace.Workspace, rows []Row, now time.Time) (UnlockAction, error) {
	if w == nil || !KnownUnitID(w.ID.String()) || now.IsZero() {
		return NoUnlock, ErrInvalid
	}
	if strings.TrimSpace(r.Reason) == "" || audit.ValidateReason(r.Reason) != nil {
		return NoUnlock, ErrInvalidRelease
	}
	u := Unit{Noun: "Workspace", Namespace: w.Ref.Namespace.String(), Name: w.Ref.Name.String(), ID: w.ID.String()}
	open, err := releaseJobs(rows, u, now)
	if err != nil {
		return NoUnlock, err
	}

	action := unlockAction(w.Lock, open)
	if action == RemoveOtherLock && r.Jobs == nil {
		return action, nil
	}
	want, err := r.jobSet()
	if err != nil {
		return NoUnlock, err
	}
	if !maps.Equal(open, want) {
		return NoUnlock, ErrChanged
	}
	return action, nil
}

func unlockAction(lock workspace.Lock, open map[string]struct{}) UnlockAction {
	if !lock.Locked() {
		return ReleaseHolds
	}
	if _, held := open[lock.JobID]; held && lock.TakenBy("", lock.JobID) {
		return ReleaseHolds
	}

	return RemoveOtherLock
}

type restrictedUnlockKey struct{}

// RestrictHeldUnlock preserves a refusal based on authentication or channel
// facts that an audit entry cannot carry. It never grants permission.
func RestrictHeldUnlock(ctx context.Context) context.Context {
	return context.WithValue(ctx, restrictedUnlockKey{}, true)
}

// CanRemoveOtherLock limits an already authorized ordinary force-unlock
// on a held workspace to another holder's lock. The transaction supplies
// the stored lock, never the proposed unlocked workspace. It must still
// refuse competing claims. The audit facts cannot grant forced access.
func CanRemoveOtherLock(
	ctx context.Context,
	w *workspace.Workspace,
	rows []Row,
	now time.Time,
	entry *audit.Entry,
) bool {
	if ctx.Value(restrictedUnlockKey{}) != nil {
		return false
	}
	if w == nil || entry == nil || entry.ObjectID != w.ID.String() || entry.Namespace != w.Ref.Namespace ||
		entry.Action != string(identity.ActionUnitWriteForced) || entry.Subject == "" {
		return false
	}
	var actor identity.Principal
	actor.Kind, actor.JobID = identity.Kind(entry.PrincipalKind), entry.JobID
	if workspace.JobFrom(ctx) != "" || AgentChannel(audit.ChannelFrom(ctx)) || !ReleasePerson(actor, entry) {
		return false
	}
	req := ReleaseRequest{Jobs: nil, Reason: entry.Reason}
	action, err := req.CheckHeldUnlock(w, rows, now)

	return err == nil && action == RemoveOtherLock
}
