// Package previewexemption checks one extra preview approval in trusted policy.
// A waiver is neither a review nor permission to start any operation.
package previewexemption

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Scope binds one class in a specific version of a trusted rule to its target.
type Scope struct {
	NamespaceID, UnitID, RuleID, Revision, ClassID string
}

// Expiry requires a positive choice even for permanent exemptions.
type Expiry string

// Expiry choices.
const (
	Dated    Expiry = "dated"
	NoExpiry Expiry = "NO_EXPIRY"
)

// Record contains protected audit data. End is exclusive.
type Record struct {
	Scope                          Scope
	PrincipalID, CreatorID, Reason string
	Created                        time.Time
	Expiry                         Expiry
	End                            time.Time
}

// Exemption holds a validated snapshot. Its zero value cannot waive a rule.
type Exemption struct{ record Record }

// ErrInvalid omits all submitted fields.
var ErrInvalid = errors.New("invalid preview exemption")

const (
	maxID     = 128
	maxReason = 512
)

func (s Scope) valid() bool {
	_, err := namespace.ParseID(s.NamespaceID)
	return err == nil && ident.Valid(s.UnitID, maxID) && !strings.Contains(s.UnitID, ".") &&
		ident.Valid(s.RuleID, maxID) && ident.Valid(s.Revision, maxID) && ident.Valid(s.ClassID, maxID)
}

func (r Record) validLifetime() bool {
	if !r.Created.After(time.Time{}) {
		return false
	}
	switch r.Expiry {
	case Dated:
		return r.End.After(r.Created)
	case NoExpiry:
		return r.End.IsZero()
	default:
		return false
	}
}

func printable(reason string) bool {
	return len(reason) <= maxReason && utf8.ValidString(reason) && strings.TrimSpace(reason) != "" &&
		!ident.HasHidden(reason)
}

// New checks both new and restored records, independent of write validation.
func New(r Record) (Exemption, error) {
	if !r.Scope.valid() || !principal.ValidID(r.PrincipalID) || !principal.ValidID(r.CreatorID) ||
		!printable(r.Reason) || !r.validLifetime() {
		return Exemption{}, ErrInvalid
	}
	return Exemption{record: r}, nil
}

// Result is the current state of an independent requirement. Unknown values block.
type Result uint8

// Independent gate results.
const (
	Pass Result = iota + 1
	Pending
	Block
)

// Gates lists checks which even a trusted rule cannot waive.
type Gates struct {
	Fork, AuthorGrant, PlanPolicy, PlatformLimits, ProfileAccess, CredentialFlags, IdentityFlag Result
}

// Pusher uses a current stored forge link and membership in the scoped class.
type Pusher struct {
	PrincipalID    string
	Linked, Member bool
}

// Evidence covers all pushes from the protected base to this head.
// A commit author string alone cannot supply any of these facts.
type Evidence struct {
	Scope              Scope
	Base, Head         string
	Complete, Verified bool
	Pushers            []Pusher
}

// Facts must come from fresh authorized reads at the point of use.
// Never accept policy, gate results or evidence from a request or branch.
type Facts struct {
	TrustedExtra bool `json:"-"`
	Scope        Scope
	Base, Head   string
	Evidence     Evidence
	Gates        Gates
}

func (f Facts) currentRange() bool {
	return ident.Valid(f.Base, maxID) && f.Evidence.Base == f.Base &&
		ident.Valid(f.Head, maxID) && f.Evidence.Head == f.Head
}

func (f Facts) matches(id string) bool {
	proof := f.Evidence
	if !proof.Complete || !proof.Verified || proof.Scope != f.Scope || !f.currentRange() || len(proof.Pushers) == 0 {
		return false
	}
	for _, pusher := range proof.Pushers {
		if !pusher.Linked || !pusher.Member || pusher.PrincipalID != id {
			return false
		}
	}
	return true
}

// Outcome concerns only the extra rule.
type Outcome string

// Decisions for one extra rule.
const (
	Deny       Outcome = "deny"
	Wait       Outcome = "wait"
	WaiveExtra Outcome = "waive_extra"
)

// Decision carries protected record data only when the rule matches.
type Decision struct {
	Outcome Outcome
	Code    string
	Record  Record
}

func refusal(out Outcome, code string) Decision {
	var empty Record
	return Decision{Outcome: out, Code: code, Record: empty}
}

func (g Gates) refusal() (Decision, bool) {
	var pending string
	for _, gate := range []struct {
		code   string
		result Result
	}{
		{"fork", g.Fork},
		{"author_grant", g.AuthorGrant},
		{"plan_policy", g.PlanPolicy},
		{"platform_limits", g.PlatformLimits},
		{"profile_access", g.ProfileAccess},
		{"credential_flags", g.CredentialFlags},
		{"identity_flag", g.IdentityFlag},
	} {
		if gate.result != Pass && gate.result != Pending {
			return refusal(Deny, gate.code), true
		}
		if gate.result == Pending && pending == "" {
			pending = gate.code
		}
	}
	if pending != "" {
		return refusal(Wait, pending), true
	}
	var none Decision
	return none, false
}

// Check evaluates a snapshot. It does not grant dispatch or settings access.
func (e Exemption) Check(f Facts, now time.Time) Decision {
	r := e.record
	if !f.TrustedExtra || r.Created.IsZero() || r.Scope != f.Scope {
		return refusal(Deny, "policy")
	}
	if decision, stop := f.Gates.refusal(); stop {
		return decision
	}
	if !f.matches(r.PrincipalID) {
		return refusal(Wait, "actor")
	}
	if now.Before(r.Created) {
		return refusal(Wait, "inactive")
	}
	if r.Expiry == Dated && !now.Before(r.End) {
		return refusal(Wait, "expired")
	}
	return Decision{Outcome: WaiveExtra, Code: "matched", Record: r}
}

// Kind distinguishes advance notice from a lapse at or after the end.
type Kind string

// Lifecycle events.
const (
	Notice Kind = "notice"
	Lapse  Kind = "lapse"
)

// Event is due work for a protected writer. It does not assert delivery.
type Event struct {
	Kind   Kind
	Record Record
}

// Due repeats until the caller records the event. A nonpositive lead
// disables advance notice but cannot suppress a lapse.
func (e Exemption) Due(now time.Time, lead time.Duration) Event {
	r := e.record
	var none Event
	switch {
	case r.Expiry != Dated || now.Before(r.Created):
		return none
	case !now.Before(r.End):
		return Event{Kind: Lapse, Record: r}
	case !now.Add(lead).Before(r.End):
		return Event{Kind: Notice, Record: r}
	default:
		return none
	}
}
