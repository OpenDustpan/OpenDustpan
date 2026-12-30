// Package changeholdsvc checks the authority to release a change hold.
package changeholdsvc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrMissingDependency reports a release check without its authorizer or audit store.
var ErrMissingDependency = errors.New("release needs an authorizer and an audit store")

// ReleaseGuard checks a release at the point of use, independently of the route.
type ReleaseGuard struct {
	Authorizer identity.Authorizer
	Audit      audit.Store
}

// Authorize checks the authenticated principal on the resolved unit. The
// caller supplies the namespace fence of that lookup and the audit facts of
// the request. A refusal writes a denied entry. The transaction that releases
// the holds must write its own success entry.
func (g ReleaseGuard) Authorize(
	ctx context.Context, p identity.Principal, unit identity.Object, fence namespace.Fence, by audit.Entry,
) error {
	switch {
	case g.Authorizer == nil || g.Audit == nil:
		return ErrMissingDependency
	case strings.TrimSpace(p.Subject) == "":
		return identity.ErrUnauthenticated
	case !resolvedUnit(unit, fence):
		return identity.ErrInvalidObject
	}

	// Do not let an entry hide an agent channel of the request, or an
	// ordinary request channel hide an agent entry. Audit the same channel.
	if channel := audit.ChannelFrom(ctx); by.Channel == "" || agentChannel(channel) {
		by.Channel = channel
	}

	const action = identity.ActionUnitWriteForced
	reason := "only a person can release a change hold"
	var denial error = &identity.DeniedError{Subject: p.Subject, Action: action, Object: unit}
	if person(p, &by) {
		err := g.Authorizer.Authorize(ctx, p, action, unit)
		if err == nil {
			return nil
		}
		if !errors.Is(err, identity.ErrDenied) {
			return fmt.Errorf("authorize change hold release: %w", err)
		}
		denial, reason = err, "change hold release denied by policy"
	}

	entry := deniedEntry(p, unit, &by, reason)
	if _, err := g.Audit.Append(ctx, fence, entry); err != nil {
		return errors.Join(denial, fmt.Errorf("record change hold release denial: %w", err))
	}

	return denial
}

func resolvedUnit(unit identity.Object, fence namespace.Fence) bool {
	return unit.IsUnit() && changehold.KnownUnitID(unit.UnitID()) &&
		fence.Namespace != "" && unit.Namespace() == fence.Namespace
}

func deniedEntry(
	p identity.Principal, unit identity.Object, by *audit.Entry, reason string,
) audit.Entry {
	// Copy only the request facts. Neither an unvalidated reason nor any
	// caller-supplied changes belong to the denial.
	var entry audit.Entry
	entry.At, entry.Namespace = time.Now().UTC(), unit.Namespace()
	entry.Subject, entry.TokenID, entry.JobID = p.Subject, p.TokenID, p.JobID
	if p.Kind.Known() {
		entry.PrincipalKind = string(p.Kind)
	}
	entry.Action, entry.Object, entry.ObjectID = string(identity.ActionUnitWriteForced), unit.String(), unit.UnitID()
	entry.Outcome, entry.Kind, entry.Reason = audit.OutcomeDenied, audit.KindChange, reason
	entry.SourceIP, entry.UserAgent, entry.RequestID = by.SourceIP, by.UserAgent, by.RequestID
	entry.Channel, entry.Origin = by.Channel, by.Origin

	return entry
}

// ActsAsPerson also accepts an unknown kind. ADR 474 needs an explicit
// person, with neither a job mark nor an agent acting on the person's behalf.
func person(p identity.Principal, by *audit.Entry) bool {
	if p.Kind != identity.KindPerson || p.ClaimsJob() {
		return false
	}
	if by.Origin != nil && (by.Origin.Run() != "" || by.Origin.Session() != "") {
		return false
	}
	if agentChannel(by.Channel) {
		return false
	}

	return p.Credential == "" || p.Credential == identity.CredentialAccessToken ||
		p.Credential == identity.CredentialSession
}

func agentChannel(c audit.Channel) bool {
	return c == audit.ChannelAgent || c == audit.ChannelMCP || c == audit.ChannelMCPProxy
}
