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

// ErrMissingDependency reports an incomplete release service.
var ErrMissingDependency = errors.New("change hold release is missing a dependency")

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
	var in changehold.Release
	in.Principal, in.Unit, in.Fence, in.By = p, unit, fence, by

	return g.checkActor(ctx, &in)
}

// checkActor keeps only trusted request facts for the transaction.
func (g ReleaseGuard) checkActor(ctx context.Context, in *changehold.Release) error {
	p, unit, fence := in.Principal, in.Unit, in.Fence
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
	in.By = releaseFacts(ctx, &in.By)

	const action = identity.ActionUnitWriteForced
	reason := "only a person can release a change hold"
	var denial error = &identity.DeniedError{Subject: p.Subject, Action: action, Object: unit}
	if changehold.ReleasePerson(p, &in.By) {
		err := g.Authorizer.Authorize(ctx, p, action, unit)
		if err == nil {
			return nil
		}
		if !errors.Is(err, identity.ErrDenied) {
			return fmt.Errorf("authorize change hold release: %w", err)
		}
		denial, reason = err, "change hold release denied by policy"
	}

	return g.deny(ctx, in, reason, denial)
}

func resolvedUnit(unit identity.Object, fence namespace.Fence) bool {
	return unit.IsUnit() && changehold.KnownUnitID(unit.UnitID()) &&
		fence.Namespace != "" && unit.Namespace() == fence.Namespace
}

func releaseFacts(ctx context.Context, by *audit.Entry) audit.Entry {
	var facts audit.Entry
	facts.SourceIP, facts.UserAgent, facts.RequestID = by.SourceIP, by.UserAgent, by.RequestID
	facts.Channel, facts.Origin = by.Channel, by.Origin
	if channel := audit.ChannelFrom(ctx); facts.Channel == "" || changehold.AgentChannel(channel) {
		facts.Channel = channel
	}

	return facts
}

// A client disconnect cannot cancel the denial. Bound the append as for
// other service refusals.
const denialWriteTimeout = 5 * time.Second

func (g ReleaseGuard) deny(ctx context.Context, in *changehold.Release, reason string, denial error) error {
	p, unit := in.Principal, in.Unit
	entry := in.By
	entry.At, entry.Namespace = time.Now().UTC(), unit.Namespace()
	entry.Subject, entry.TokenID, entry.JobID = p.Subject, p.TokenID, p.JobID
	if p.Kind.Known() {
		entry.PrincipalKind = string(p.Kind)
	}
	entry.Action, entry.Object, entry.ObjectID = string(identity.ActionUnitWriteForced), unit.String(), unit.UnitID()
	entry.Outcome, entry.Kind, entry.Reason = audit.OutcomeDenied, audit.KindChange, reason

	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), denialWriteTimeout)
	defer cancel()
	if _, err := g.Audit.Append(write, in.Fence, entry); err != nil {
		return errors.Join(denial, fmt.Errorf("record change hold release denial: %w", err))
	}

	return denial
}
