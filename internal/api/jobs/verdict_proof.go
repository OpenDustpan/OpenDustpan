package jobs

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// verdictProof keeps only the bound step and the window of the session.
type verdictProof struct {
	owner  string
	at     time.Time
	auth   job.ConfirmAuth
	window time.Duration
}

func proofOf(c *sessionauth.Caller) *verdictProof {
	if c == nil || c.Access == nil {
		return nil
	}
	m := &c.Match
	// Defense in depth: the session service checks the owner and BindFact
	// checks the sign-in. A verdict also requires an explicit generation.
	if m.Owner.Kind != principal.KindPerson || m.Owner.ID != m.Session.PrincipalID ||
		c.Access.Generation == 0 || c.Access.Generation != m.Generation || m.Generation != m.Session.Generation {
		return nil
	}
	auth := stepKind(c.Fresh.Kind)
	if auth == "" {
		return nil
	}
	window := m.Policy.TokenFreshness
	if session.ValidTokenFreshness(window) != nil || c.Fresh.At.IsZero() {
		return nil
	}

	return &verdictProof{owner: m.Owner.ID, auth: auth, at: c.Fresh.At, window: window}
}

func stepKind(kind session.FreshKind) job.ConfirmAuth {
	if kind == session.FreshPasskey || kind == session.FreshMFA {
		return job.ConfirmAuthMFA
	}
	if kind == session.FreshSSO {
		return job.ConfirmAuthSSO
	}

	return ""
}

func (h *Handler) verdictActor(
	ctx context.Context, p identity.Principal, t *target, v job.Verdict, step stepRequirement,
) job.Actor {
	a := job.Actor{Principal: p, Agent: "", Mode: "", ConfirmAuth: "", AuthAt: time.Time{}}
	// Defense in depth: the service checks the credential and age again.
	// A token never inherits a step from a cookie on the same request.
	proof := t.proof
	if proof == nil || v != job.VerdictApprove || p.Kind != identity.KindPerson ||
		p.Credential != identity.CredentialSession || p.TokenID != "" {
		return a
	}

	guard, err := freshstep.NewGuard(step, func(context.Context, string) error {
		if !sessionauth.Fresh(h.clock(), proof.at, proof.window) {
			return job.ErrAuthStale
		}
		return nil
	})
	// Require also returns nil when the policy skips the check. In that
	// case the actor must carry no claim of fresh authentication.
	if err == nil && guard.Require(ctx, p.Subject) == nil && step {
		a.ConfirmAuth, a.AuthAt = proof.auth, proof.at
	}
	return a
}
