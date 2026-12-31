package mfasvc

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ClosedGate takes the place of a Gate on a server that has the MFA settings
// but cannot keep a second factor. While built-in MFA is on, it refuses each
// password: the server never ignores a setting that it cannot apply.
type ClosedGate struct {
	policy mfa.PolicySource
	audit  Auditor
	now    func() time.Time
	log    *slog.Logger
}

// NewClosedGate returns a ClosedGate. It returns ErrMissingDependency for a
// dependency that is nil.
func NewClosedGate(
	policy mfa.PolicySource, entries Auditor, now func() time.Time, log *slog.Logger,
) (*ClosedGate, error) {
	if policy == nil || entries == nil || now == nil || log == nil {
		return nil, fmt.Errorf("%w: policy, audit, clock or log", ErrMissingDependency)
	}

	return &ClosedGate{policy: policy, audit: entries, now: now, log: log}, nil
}

// Begin asks for no second factor while built-in MFA is off. Else it returns
// mfa.ErrUnavailable after the audit entry of the denial.
func (g *ClosedGate) Begin(ctx context.Context, base audit.Entry, f *FirstFactor) (PendingSignIn, error) {
	p, err := g.policy.Policy(ctx)
	if err == nil && !p.Enabled {
		return passwordAlone(), nil
	}

	cause := "the server cannot keep a second factor"
	if err != nil {
		cause = "the MFA policy cannot be read"
	}

	e := base
	e.At, e.Namespace, e.Kind, e.Outcome = g.now(), audit.ServerScope, audit.KindSecurity, audit.OutcomeDenied
	e.Action, e.Object = ActionSecondFactorRefused, principal.Ref(f.PersonID)
	e.Changes = []audit.Change{{Key: causeKey, Old: nil, New: cause, Layer: "", TakesEffect: ""}}

	// A client that closes its connection cannot stop the append.
	appendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), denyTimeout)
	defer cancel()

	if _, auditErr := g.audit.AppendServer(appendCtx, e); auditErr != nil {
		g.log.ErrorContext(ctx, "the entry of a refused sign-in was not written",
			slog.String("error", auditErr.Error()))
	}

	if err != nil {
		return passwordAlone(), fmt.Errorf("%w: %s: %w", mfa.ErrUnavailable, cause, err)
	}

	return passwordAlone(), fmt.Errorf("%w: %s", mfa.ErrUnavailable, cause)
}

// passwordAlone is the answer of a gate that asks for no second factor.
func passwordAlone() PendingSignIn {
	return PendingSignIn{ExpiresAt: time.Time{}, Cookie: "", Needed: false}
}
