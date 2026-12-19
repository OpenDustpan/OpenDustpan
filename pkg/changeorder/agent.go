package changeorder

import (
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
)

// Method names a method of the change order service, for the rules of
// agents.
type Method string

// The methods that CheckAgent knows. A later method joins with its own row.
const (
	MethodCreate Method = "create"
	MethodGet    Method = "get"
	MethodList   Method = "list"
	MethodClose  Method = "close"
	MethodExpire Method = "expire"
)

// isAgent reports whether a acts as an agent: the kind agent, an agent
// reference, or a kind that is not known. An unknown kind counts as an
// agent, so the check fails closed.
func (a Actor) isAgent() bool {
	if a.Kind == identity.KindAgent || a.Agent != "" {
		return true
	}

	return a.Kind != "" && !a.Kind.Known()
}

// CheckAgent returns nil when the actor a can call the method m, and an
// error that wraps ErrAgentDenied when it cannot. An agent reads change
// orders, and never creates, closes or expires one. A method that the check
// does not know gives ErrAgentDenied for each actor.
func CheckAgent(m Method, a Actor) error {
	switch m {
	case MethodGet, MethodList:
		return nil
	case MethodCreate, MethodClose, MethodExpire:
		if a.isAgent() {
			return fmt.Errorf("%w: method %q", ErrAgentDenied, m)
		}

		return nil
	default:
		return fmt.Errorf("%w: method %q is not known", ErrAgentDenied, m)
	}
}

// CheckAgent returns nil when a can call the method m, as the package
// function CheckAgent does.
func (a Actor) CheckAgent(m Method) error {
	return CheckAgent(m, a)
}

// Close returns o ended closed by the closure c, with the version plus 1.
// It checks the reason, the agent rule, the author by the stable principal
// ID and the table of transitions, in this order, and returns o unchanged
// on an error. ErrReasonRequired, ErrInvalid, ErrAgentDenied, ErrNotAuthor,
// ErrApplying, ErrFinished.
func (o Order) Close(c Closure) (Order, error) {
	c.At = c.At.UTC().Truncate(time.Millisecond)

	// Defense in depth: Closure.check refuses an empty reason too. This check
	// stays first so that a close with no reason gives ErrReasonRequired
	// before the agent rule, and does not rely on the order of Closure.check.
	if strings.TrimSpace(c.Reason) == "" {
		return o, ErrReasonRequired
	}

	if err := CheckAgent(MethodClose, c.By); err != nil {
		return o, err
	}

	if err := c.check(); err != nil {
		return o, err
	}

	if !o.isAuthor(c.By.PrincipalID) {
		return o, fmt.Errorf("%w: principal %q", ErrNotAuthor, c.By.PrincipalID)
	}

	to, err := Next(o.state, EventClose)
	if err != nil {
		return o, err
	}

	if c.At.Before(o.updatedAt) {
		return o, fmt.Errorf("%w: close time is before the last write", ErrInvalid)
	}

	next := o
	next.state = to
	next.closure = c
	next.closed = true
	next.version = o.version + 1
	next.updatedAt = c.At
	next.current = o.current.clone()

	return next, nil
}

// Expire returns o ended expired at now, with the version plus 1. It applies
// the table of transitions first, so a terminal order gives ErrFinished and
// an order in applying gives ErrTransition. An order with a write after now
// minus DefaultIdleTimeout gives ErrTransition. It returns o unchanged on an
// error.
func (o Order) Expire(now time.Time) (Order, error) {
	now = now.UTC().Truncate(time.Millisecond)

	to, err := Next(o.state, EventExpire)
	if err != nil {
		return o, err
	}

	if o.updatedAt.After(now.Add(-DefaultIdleTimeout)) {
		return o, fmt.Errorf("%w: the change order saw a write at %s, less than %s ago",
			ErrTransition, o.updatedAt.Format(time.RFC3339), DefaultIdleTimeout)
	}

	next := o
	next.state = to
	next.version = o.version + 1
	next.updatedAt = now
	next.current = o.current.clone()

	return next, nil
}
