package history

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// DenialLog appends the audit entry of an expiry that the authorizer refused.
// audit.Store implements it.
type DenialLog interface {
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

// ExpirerConfig holds the dependencies of an Expirer.
type ExpirerConfig struct {
	// Redactor redacts the item. It is required.
	Redactor Redactor
	// Housekeeping is the principal of the purpose history-retention
	// (principal.Housekeeping). It is required: it must be a service principal
	// whose subject is not a server subject.
	Housekeeping identity.Principal
	// Authorizer decides each expiry from stored grants. It is required.
	Authorizer identity.Authorizer
	// Denials takes the audit entry of an expiry that the authorizer refused.
	// It is required.
	Denials DenialLog
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// Expirer redacts the items whose retention period ended. It acts as the
// principal of the purpose history-retention and asks the authorizer for the
// action unit:redact on the unit of each item before it redacts. It has no
// default principal and never acts as the server.
type Expirer struct {
	redactor     Redactor
	housekeeping identity.Principal
	authorizer   identity.Authorizer
	denials      DenialLog
	now          func() time.Time
}

// NewExpirer returns an Expirer. It returns ErrMissingDependency when a port
// is missing, or when Housekeeping is not a service principal with a subject
// of its own.
func NewExpirer(cfg ExpirerConfig) (*Expirer, error) {
	if cfg.Redactor == nil || cfg.Authorizer == nil || cfg.Denials == nil {
		return nil, fmt.Errorf("%w: redactor, authorizer and denial log", ErrMissingDependency)
	}

	// Defense in depth: the caller passes principal.Housekeeping. This check
	// stays so that a caller cannot build the expiry with no principal, a
	// person, or a server subject. It does not rely on the authorizer.
	if cfg.Housekeeping.Subject == "" || strings.HasPrefix(cfg.Housekeeping.Subject, "@") ||
		cfg.Housekeeping.Kind != identity.KindService {
		return nil, fmt.Errorf("%w: housekeeping principal of the retention", ErrMissingDependency)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &Expirer{
		redactor: cfg.Redactor, housekeeping: cfg.Housekeeping, authorizer: cfg.Authorizer, denials: cfg.Denials,
		now: now,
	}, nil
}

// Expire redacts the item of r at the end of its retention period. unit is the
// object of the unit of the item: the authorizer decides unit:redact on it.
// Expire sets the actor, the cause, the reason and the time of r itself, so a
// caller cannot name another actor or reason. r holds the ID, the item, the
// item key and the blobs. It returns:
//   - ErrInvalidRedaction when unit is not the unit of the item. It changes
//     nothing, and it writes one audit entry with the outcome denied,
//   - an error that wraps identity.ErrDenied when the authorizer refuses. It
//     changes nothing, and it writes one audit entry with the outcome denied
//     that names the principal,
//   - the errors of Redactor.Redact.
func (x *Expirer) Expire(
	ctx context.Context, unit identity.Object, r Redaction, targets []string, fence namespace.Fence,
) (Redaction, error) {
	if err := checkExpiryUnit(unit, r.Item.Unit); err != nil {
		return Redaction{}, x.refuseUnit(ctx, unit, r, fence, err)
	}

	if err := x.authorizer.Authorize(ctx, x.housekeeping, identity.ActionUnitRedact, unit); err != nil {
		return Redaction{}, x.deny(ctx, unit, r, fence, err)
	}

	r.At = x.now().UTC()
	r.By = Actor{Subject: x.housekeeping.Subject, TokenID: "", JobID: ""}
	r.Cause = CauseRetention
	r.Reason = RetentionReason

	entry := x.entry(ctx, unit, r, audit.OutcomeSuccess, RetentionReason)

	stored, err := x.redactor.Redact(ctx, r, targets, entry, fence)
	if err != nil {
		return Redaction{}, fmt.Errorf("expire item %s: %w", r.Item.Item, err)
	}

	return stored, nil
}

// checkExpiryUnit refuses a unit object that is not the unit of the item. The
// authorizer decides on the object that this check returns, so the object must
// be the unit that the redaction changes. The object must carry the stable ID
// of the unit: a name is a label, and a name-only object can name another unit
// than the item (fail closed).
func checkExpiryUnit(obj identity.Object, u Unit) error {
	if !obj.IsUnit() || obj.Namespace() != u.Namespace || obj.Tool() != u.Tool ||
		obj.UnitID() == "" || obj.UnitID() != u.ID {
		return fmt.Errorf("%w: the unit object does not name the unit of the item", ErrInvalidRedaction)
	}

	return nil
}

// refuseUnit writes the audit entry of an expiry whose unit object is not the
// unit of the item, and returns the refusal. The entry names the namespace of
// the item, so it is in the namespace of the fence. Defense in depth: the
// authorizer and the redactor do not rely on this refusal, and this refusal
// does not rely on them.
func (x *Expirer) refuseUnit(
	ctx context.Context, unit identity.Object, r Redaction, fence namespace.Fence, refusal error,
) error {
	e := x.entry(ctx, unit, r, audit.OutcomeDenied, "the unit object does not name the unit of the item")
	e.Namespace = r.Item.Unit.Namespace

	// A zero unit object has no text, and an entry needs an object, so the
	// entry names the namespace of the item instead.
	if e.Object == "" {
		e.Object = identity.NamespaceObject(r.Item.Unit.Namespace).String()
	}

	if _, err := x.denials.Append(ctx, fence, e); err != nil {
		return errors.Join(refusal, fmt.Errorf("write the denial entry: %w", err))
	}

	return refusal
}

// deny writes the audit entry of a refused expiry and returns the refusal.
// An authorizer error that is not a denial also refuses the expiry (fail
// closed).
func (x *Expirer) deny(
	ctx context.Context, unit identity.Object, r Redaction, fence namespace.Fence, cause error,
) error {
	refusal := fmt.Errorf("expire item %s: %w", r.Item.Item, cause)
	if !errors.Is(cause, identity.ErrDenied) {
		refusal = fmt.Errorf("expire item %s: %w: %w", r.Item.Item, identity.ErrDenied, cause)
	}

	e := x.entry(
		ctx,
		unit,
		r,
		audit.OutcomeDenied,
		"the grants of the housekeeping principal, or the IP allowlist of the namespace, do not allow the redaction",
	)
	if _, err := x.denials.Append(ctx, fence, e); err != nil {
		return errors.Join(refusal, fmt.Errorf("write the denial entry: %w", err))
	}

	return refusal
}

// entry makes the audit entry of an expiry. It names the principal, the unit
// and the item, and never the content. The channel is the channel of the run,
// from ctx.
func (x *Expirer) entry(
	ctx context.Context, unit identity.Object, r Redaction, outcome audit.Outcome, reason string,
) audit.Entry {
	return audit.Entry{
		At: x.now().UTC(), Namespace: unit.Namespace(), Subject: x.housekeeping.Subject, IDPSubject: "", TokenID: "",
		Action: string(identity.ActionUnitRedact), Object: unit.String(), Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelFrom(ctx),
		Kind: audit.KindChange, Outcome: outcome, RequestID: "", ObjectID: r.Item.Item, PrevHash: "", Hash: "",
		Sequence: 0, FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: "", Reason: reason,
		Origin: nil,
	}
}
