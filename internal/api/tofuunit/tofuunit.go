// Package tofuunit holds what the two OpenTofu adapters share about a
// workspace as a unit: its authorization object, the overrides that a caller
// may use on it, and the audit entries of a request on it. The TFE-compatible
// API and the OpenTofu http backend never call each other; both call this
// package, so an override and its audit entry follow one rule whichever
// protocol the CLI speaks.
package tofuunit

import (
	"context"
	"errors"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Tool is the tool name of a workspace in a unit reference. Both OpenTofu
// adapters use it, so the console shows one tool for both.
const Tool = "opentofu"

// ChannelHeader is the request header that declares where a request comes
// from: "api" or "console". The audit entry records it as declared; unknown
// values are "api".
const ChannelHeader = "Dustpan-Channel"

// JobUnlockText tells a job why it cannot end a lock that does not name it,
// and who can. The TFE-compatible API puts it next to the safe
// holder name.
const JobUnlockText = "A job token ends only a lock that names its job. " +
	"A person ends this lock with `tofu force-unlock`, outside the job."

// Object returns the authorization object of the workspace ref.
func Object(ref workspace.Ref) (identity.Object, error) {
	return identity.UnitObject(Tool, ref.Namespace, ref.Name.String())
}

// Namespaces is the namespace use case that the rules need.
// namespace.Service implements it.
type Namespaces interface {
	// Get returns the namespace called name, or namespace.ErrNotFound.
	Get(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// ErrNoAuditStore is the refusal of Append when Rules has no audit store.
var ErrNoAuditStore = errors.New("tofuunit: no audit store")

// Rules checks the overrides of a caller on a workspace and writes the audit
// entries of OpenTofu requests. Authz, Namespaces, Audit and Guard must be
// set: Append refuses to run without an audit store.
type Rules struct {
	Authz      identity.Authorizer
	Namespaces Namespaces
	Audit      audit.Store
	Guard      *refusal.Recorder
}

// UndecidedError reports that the store did not answer the check of an override
// action. The caller holds no override then, and the write does not go on. It
// wraps the error of the Authorizer, which wraps namespace.ErrUnavailable, so
// the answer is 503 and not a refusal. RecordOverrideRefusal writes its entry.
type UndecidedError struct {
	// Action is the override action that the Authorizer could not decide.
	Action identity.Action
	// Err is the error of the Authorizer.
	Err error
}

// Error implements error.
func (e *UndecidedError) Error() string {
	return "authorize " + string(e.Action) + ": " + e.Err.Error()
}

// Unwrap returns the error of the Authorizer.
func (e *UndecidedError) Unwrap() error { return e.Err }

// Allowance returns the overrides that p may use on the workspace w, whose
// object is obj: the switch of the namespace narrowed by the switch of the
// unit, and the action of each override. It refuses nothing: the domain
// refuses an override that the result does not allow, and the store checks
// the switches again in the transaction of the write. When the store does not
// answer the check of an action, it returns an UndecidedError and no override.
func (u Rules) Allowance(
	ctx context.Context, p identity.Principal, w workspace.Workspace, obj identity.Object,
) (namespace.Overrides, error) {
	ns, err := u.Namespaces.Get(ctx, w.Ref.Namespace)
	if err != nil {
		return namespace.Overrides{}, err
	}

	allow := ns.Overrides.And(w.Overrides)

	if allow.Forced {
		if allow.Forced, err = u.permits(ctx, p, identity.ActionUnitWriteForced, obj); err != nil {
			return namespace.Overrides{}, err
		}
	}

	if allow.Unlocked {
		if allow.Unlocked, err = u.permits(ctx, p, identity.ActionUnitWriteUnlocked, obj); err != nil {
			return namespace.Overrides{}, err
		}
	}

	return allow, nil
}

// OverrideAction returns the action of override. Any value but
// workspace.OverrideUnlocked is a forced write, the stronger of the two, so
// an unknown value never reads as the weaker action.
func OverrideAction(override workspace.Override) identity.Action {
	if override == workspace.OverrideUnlocked {
		return identity.ActionUnitWriteUnlocked
	}

	return identity.ActionUnitWriteForced
}

// ReasonManualLock is the reason of the audit entry of a state write that a
// manual lock stopped. It holds no text of the person who made the lock.
const ReasonManualLock = "a manual lock stopped a state write without the tool lock"

// RecordOverrideRefusal writes the refusal record of a write that the
// workspace refused because an override is off or not granted. The switch
// check in the domain and the permits check of Allowance write none, and the
// 403 alone leaves no trace. For an UndecidedError of Allowance, it writes a
// record that names the outage. It writes a refusal record also for an unlocked
// write that a manual lock stopped: the entry of the override can be in the log
// before the store refuses, so the log must also say that the write did not
// happen. It does nothing for any other error.
func (u Rules) RecordOverrideRefusal(
	ctx context.Context, r *http.Request, p identity.Principal, obj identity.Object, err error,
) {
	if undecided, ok := errors.AsType[*UndecidedError](err); ok {
		u.Guard.Record(ctx, r, p, refusal.Denial{
			Action: undecided.Action, Object: obj, Reason: refusal.ReasonStoreLost, ReasonWithin: nil, Window: 0,
		})

		return
	}

	if errors.Is(err, manuallock.ErrLocked) {
		// A manual lock stops only a write that holds no tool lock.
		// The code keeps this refusal apart from a refusal of the switch in the
		// same window: one of them must not hide the other.
		u.Guard.RecordKeyed(ctx, r, p, refusal.Denial{
			Action:       identity.ActionUnitWriteUnlocked,
			Object:       obj,
			Reason:       ReasonManualLock,
			ReasonWithin: nil,
			Window:       0,
		}, refusal.KeyHint{Code: errcode.LockLocked, ByClient: false})

		return
	}

	if !errors.Is(err, workspace.ErrOverrideRefused) {
		return
	}

	// The action comes from the typed refusal, never from its text. A refusal
	// without a type is a forced write.
	action := identity.ActionUnitWriteForced
	if override, ok := workspace.RefusedOverride(err); ok {
		action = OverrideAction(override)
	}

	u.Guard.Record(ctx, r, p, refusal.Denial{
		Action: action, Object: obj, Reason: "override refused", ReasonWithin: nil, Window: 0,
	})
}

// RecordJobUnlockRefusal writes the denied entry of a force-unlock that the
// handler or workspace service refused because of the job of the caller.
// It runs only if the guard did not record a refusal. This includes a job that asks to end the lock of a restore. It
// does nothing for any other error.
func (u Rules) RecordJobUnlockRefusal(
	ctx context.Context, r *http.Request, p identity.Principal, obj identity.Object, err error,
) {
	reason := "the job may not force-unlock the workspace"

	if lock, ok := workspace.RefusingLock(err); ok && lock.SetByRestore() && p.ClaimsJob() {
		reason = "a job may not end the lock of a restore"
	} else if !errors.Is(err, workspace.ErrJobWrite) {
		return
	}

	u.Guard.Record(ctx, r, p, refusal.Denial{
		Action: identity.ActionUnitWriteForced, Object: obj, Reason: reason,
		ReasonWithin: nil, Window: 0,
	})
}

// Detail is what one audit entry records beyond the request and the caller.
type Detail struct {
	// At is the time of the entry. The zero time leaves it to the workspace
	// service, which stamps the time of the change.
	At        time.Time
	Action    identity.Action
	Version   string
	ValuePath string
	Kind      audit.Kind
	Outcome   audit.Outcome
	Reason    string
}

// Entry returns the audit entry of the request r by p on obj, with detail. It
// is the one place that fills the facts of an OpenTofu request: the address,
// the user agent cut on a character boundary, the channel and the
// request ID. The store assigns the sequence, the previous hash and the hash
// on append.
func Entry(r *http.Request, p identity.Principal, obj identity.Object, detail Detail) audit.Entry {
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, ChannelHeader))

	return audit.Entry{
		At:            detail.At,
		Namespace:     obj.Namespace(),
		Subject:       p.Subject,
		IDPSubject:    "",
		TokenID:       p.TokenID,
		Action:        string(detail.Action),
		Object:        obj.String(),
		Version:       detail.Version,
		ValuePath:     detail.ValuePath,
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      facts.SourceIP(),
		UserAgent:     facts.UserAgent(),
		Channel:       facts.Channel(),
		Kind:          detail.Kind,
		Outcome:       detail.Outcome,
		RequestID:     facts.RequestID(),
		ObjectID:      obj.UnitID(),
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        detail.Reason,
		PrincipalKind: string(p.Kind),
		JobID:         p.JobID,
		Origin:        nil,
	}
}

// ReadKind returns the kind of the audit entry of a read of secret values by
// p: reveal for a person, who asked to see every secret value, and
// tool-operation for any other caller. The principal decides, and the
// channel header never does.
func ReadKind(p identity.Principal) audit.Kind {
	if p.ActsAsPerson() {
		return audit.KindReveal
	}

	return audit.KindToolOperation
}

// Append writes entry in its namespace with the fence of the namespace, so
// the appends of one namespace form one sequence. It returns ErrNoAuditStore
// without an audit store, and the error of the namespace read or of the
// append; the caller refuses its answer when the entry is lost.
func (u Rules) Append(ctx context.Context, entry audit.Entry) error {
	// Defense in depth: each adapter refuses a nil audit store when it is
	// built; this check stays so that a Rules value built another way fails
	// closed and never answers as if the entry were written.
	if u.Audit == nil {
		return ErrNoAuditStore
	}

	ns, err := u.Namespaces.Get(ctx, entry.Namespace)
	if err != nil {
		return err
	}

	_, err = u.Audit.Append(ctx, ns.Fence(), entry)

	return err
}

// permits reports whether p may do action on obj. An outage is an
// UndecidedError. Any other Authorizer error denies, also one that this package
// does not know.
func (u Rules) permits(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) (bool, error) {
	err := u.Authz.Authorize(ctx, p, action, obj)
	if err == nil {
		return true, nil
	}

	if !errors.Is(err, identity.ErrDenied) && errors.Is(err, namespace.ErrUnavailable) {
		return false, &UndecidedError{Action: action, Err: err}
	}

	return false, nil
}

// ForceUnlockRefusal returns the command for the authorized workspace.
// Never send a wrapped storage error or a job identifier to the client.
func ForceUnlockRefusal(err error) (string, bool) {
	held, ok := errors.AsType[*changehold.HeldError](err)
	if !ok || held == nil || held.Running {
		return "", false
	}

	if _, parseErr := namespace.ParseName(held.Namespace); parseErr != nil || !changehold.KnownUnitID(held.UnitID) {
		return "This workspace has an open change hold.", true
	}

	return "This workspace has an open change hold. Examine the infrastructure. Then run " + held.ReleaseCommand(), true
}
