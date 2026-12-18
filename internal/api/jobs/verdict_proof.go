package jobs

import (
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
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

func (h *Handler) verdictActor(p identity.Principal, t *target, v job.Verdict) job.Actor {
	a := job.Actor{Principal: p, Agent: "", Mode: "", ConfirmAuth: "", AuthAt: time.Time{}}
	// Defense in depth: the service checks the credential and age again.
	// A token never inherits a step from a cookie on the same request.
	if t.proof != nil && v == job.VerdictApprove && p.Kind == identity.KindPerson &&
		p.Credential == identity.CredentialSession &&
		p.TokenID == "" &&
		sessionauth.Fresh(h.clock(), t.proof.at, t.proof.window) {
		a.ConfirmAuth, a.AuthAt = t.proof.auth, t.proof.at
	}
	return a
}
