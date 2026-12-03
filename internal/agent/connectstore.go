package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Sentinel errors of the connect port. An adapter returns them when the
// connect write fails, so the service and the route can answer without
// reading a driver error.
var (
	// ErrConnectFenceStale reports a connect write whose fence is not the
	// fence of the grant: the namespace changed under the connect.
	ErrConnectFenceStale = errors.New("the connect fence is stale")
	// ErrConnectGrantRefused reports a connect write whose grant check
	// refused a ceiling grant.
	ErrConnectGrantRefused = errors.New("the connect grant check refused a ceiling grant")
	// ErrConnectSponsorInvalid reports a connect write whose sponsor is
	// not a person that is not disabled, or whose sponsor list is not 1 to
	// 5 sponsors with no repeat. It is principal.ErrAgentSponsorInvalid, so
	// that the API answers both with the one code agent.sponsor-invalid.
	ErrConnectSponsorInvalid = principal.ErrAgentSponsorInvalid
	// ErrConnectSubjectTaken reports a connect that finds the agent record:
	// a second connect makes no second record.
	ErrConnectSubjectTaken = errors.New("the agent record already exists")
)

// GrantWrite is one ceiling grant of a connect write: the grant, the fence
// of its namespace (the zero fence on the installation) and the check that
// the adapter runs in the transaction of the write, after the fence check,
// with the reads of that transaction.
type GrantWrite struct {
	Grant access.Grant
	Fence namespace.Fence
	Check access.GrantCheck
}

// ConnectWrite is the one write of a model connect: the principal of the
// kind agent, its sponsors, the agent record, each ceiling grant and one
// audit entry for each write. The fields are unexported: NewConnectWrite is
// the one maker, and it checks the invariants once. ConnectModel takes no
// transaction: the adapter runs all writes in one transaction.
//
// The entries are one for the principal, one for the agent record, one for
// each sponsor and one for each grant, in that order. The first sponsor is
// the creator: the adapter records it as the creator of the record and as
// the adder of each sponsor, so every reference is a stable ID.
type ConnectWrite struct {
	principal principal.Principal
	sponsors  []string
	grants    []GrantWrite
	entries   []audit.Entry
}

// NewConnectWrite returns the connect write of the principal p, the sponsors
// and the ceiling grants, with the audit entries: one entry for the
// principal, one for the agent record, one for each sponsor and one for each
// grant. It refuses a write with no principal, a subject
// other than dusty, 0 or more than 5 sponsors, a repeated sponsor, a sponsor
// ID that is not a principal ID, a ceiling grant that names a role other
// than agent-tools-read or agent-tools, a ceiling grant without its check,
// or another count of entries. The adapter checks the same limits again in
// its transaction.
func NewConnectWrite(
	p principal.Principal, sponsors []string, grants []GrantWrite, entries []audit.Entry,
) (ConnectWrite, error) {
	if err := checkConnectPrincipal(p); err != nil {
		return ConnectWrite{}, err
	}

	if err := checkConnectSponsors(sponsors); err != nil {
		return ConnectWrite{}, err
	}

	if err := checkConnectGrants(grants); err != nil {
		return ConnectWrite{}, err
	}

	if len(entries) != 2+len(sponsors)+len(grants) {
		return ConnectWrite{}, fmt.Errorf(
			"%w: the connect write carries %d audit entries, want one for each of its %d writes",
			ErrInvalid, len(entries), 2+len(sponsors)+len(grants),
		)
	}

	return ConnectWrite{
		principal: p,
		sponsors:  slices.Clone(sponsors),
		grants:    slices.Clone(grants),
		entries:   slices.Clone(entries),
	}, nil
}

// checkConnectPrincipal returns an error when p is not the agent principal
// of a connect write.
//
// Defense in depth: the connect service builds the agent principal with the
// subject dusty and the kind agent; this check stays so that a new caller of
// the constructor cannot write another principal. It does not rely on the
// service or on the adapter, which checks the kind and the subject again in
// its transaction.
func checkConnectPrincipal(p principal.Principal) error {
	if p.ID == "" || p.Subject == "" {
		return fmt.Errorf("%w: the connect write names no principal", ErrInvalid)
	}

	if p.Subject != principal.AgentSubject || p.Kind != principal.KindAgent {
		return fmt.Errorf(
			"%w: the connect write names the subject %q of the kind %q, want the agent %q",
			ErrInvalid, p.Subject, p.Kind, principal.AgentSubject,
		)
	}

	return nil
}

// checkConnectSponsors returns an error when sponsors does not hold 1 to 5
// distinct principal IDs.
//
// Defense in depth: the connect service validates the agent record too; this
// check stays so that a new caller of the constructor cannot skip it. It does
// not rely on the service or on the adapter, which checks the same limits in
// its transaction. The rules are in principal.ValidateAgentSponsors, the one
// copy that ValidateAgentRecord also calls.
func checkConnectSponsors(sponsors []string) error {
	if err := principal.ValidateAgentSponsors(sponsors); err != nil {
		return fmt.Errorf("the connect write: %w", err)
	}

	return nil
}

// checkConnectGrants returns an error when a ceiling grant names a role
// other than agent-tools-read or agent-tools, or carries no check.
func checkConnectGrants(grants []GrantWrite) error {
	for i := range grants {
		// Defense in depth: the connect service grants only these two
		// roles, the grant check of the access service refuses a protected
		// role in the transaction, and the adapter runs that check. This
		// check stays so that a new caller of the constructor cannot pass
		// another role; it does not rely on the service, the access service
		// or the adapter.
		if role := grants[i].Grant.Role; role != access.RoleAgentToolsRead && role != access.RoleAgentTools {
			return fmt.Errorf("%w: the ceiling grant names the role %q", ErrConnectGrantRefused, role)
		}

		// Fail closed: a grant without its check cannot be checked in the
		// transaction of the write, so the connect refuses it. The adapter
		// runs the check and does not rely on this constructor.
		if grants[i].Check == nil {
			return fmt.Errorf(
				"%w: the ceiling grant %q carries no check", ErrConnectGrantRefused, grants[i].Grant.ID,
			)
		}
	}

	return nil
}

// Principal returns the agent principal of the write.
func (w ConnectWrite) Principal() principal.Principal {
	return w.principal
}

// Sponsors returns the sponsor IDs of the write.
func (w ConnectWrite) Sponsors() []string {
	return slices.Clone(w.sponsors)
}

// Grants returns the ceiling grants of the write.
func (w ConnectWrite) Grants() []GrantWrite {
	return slices.Clone(w.grants)
}

// Entries returns the audit entries of the write: one for the principal,
// one for the agent record, one for each sponsor and one for each grant.
func (w ConnectWrite) Entries() []audit.Entry {
	return slices.Clone(w.entries)
}

// ConnectStore is the persistence port of the model connect. ConnectModel
// writes all of w in ONE transaction, or none of it: the principal row, the
// sponsor rows, the agent record (only when none exists), each ceiling grant
// with its fence check, the grant check (the role and the protected-role
// rule) read INSIDE the same transaction, and one audit entry for each
// write. A failure at any step rolls back all of them. A second connect for
// the agent that exists answers ErrConnectSubjectTaken: the caller makes no
// second record, no second sponsor and no grant.
//
// No port of main takes a transaction from its caller: principal.RecordStore
// and access.GrantStore each commit their own. The service cannot compose
// them in one transaction, so this small port owns the connect transaction.
type ConnectStore interface {
	// ConnectModel writes all of w in one transaction, or none of it.
	ConnectModel(ctx context.Context, w ConnectWrite) error
}
