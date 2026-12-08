// Package housekeepingtest gives the tests of the housekeeping services an
// authorizer that decides from grants that a test adds and revokes, and a
// server audit log that keeps its entries in memory. It imports no domain
// package, so each domain test package can use it.
package housekeepingtest

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Grants is an identity.Authorizer that allows an action only to a subject that
// holds a grant of the action on the object. It has no rule in code: a test
// adds a grant with Grant and removes it with Revoke, as an operator does with
// a stored grant. It is safe for concurrent use.
type Grants struct {
	mu     sync.Mutex
	grants map[grantKey]struct{}
	asked  atomic.Int64
}

type grantKey struct {
	subject string
	action  identity.Action
	object  string
}

var _ identity.Authorizer = (*Grants)(nil)

// NewGrants returns an authorizer with no grant. It denies every check.
func NewGrants() *Grants {
	return &Grants{mu: sync.Mutex{}, grants: make(map[grantKey]struct{}), asked: atomic.Int64{}}
}

// Allowing returns an authorizer with one grant of each action on the
// installation (@server) for subject.
func Allowing(subject string, actions ...identity.Action) *Grants {
	g := NewGrants()

	for _, action := range actions {
		g.Grant(subject, action, identity.ServerObject())
	}

	return g
}

// Grant lets subject perform action on object.
func (g *Grants) Grant(subject string, action identity.Action, object identity.Object) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.grants[grantKey{subject: subject, action: action, object: object.String()}] = struct{}{}
}

// Revoke removes the grant of action on object from subject.
func (g *Grants) Revoke(subject string, action identity.Action, object identity.Object) {
	g.mu.Lock()
	defer g.mu.Unlock()

	delete(g.grants, grantKey{subject: subject, action: action, object: object.String()})
}

// Asked returns the number of Authorize calls so far.
func (g *Grants) Asked() int64 { return g.asked.Load() }

// Authorize allows a check that a grant covers, and returns a
// *identity.DeniedError for every other check.
func (g *Grants) Authorize(_ context.Context, p identity.Principal, action identity.Action, obj identity.Object) error {
	g.asked.Add(1)

	g.mu.Lock()
	defer g.mu.Unlock()

	if _, ok := g.grants[grantKey{subject: p.Subject, action: action, object: obj.String()}]; ok {
		return nil
	}

	return &identity.DeniedError{Subject: p.Subject, Action: action, Object: obj}
}

// ListObjects returns the empty scope. A housekeeping service does not list.
func (g *Grants) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	var none identity.Scope

	return none, nil
}

// AuditLog is an audit.ServerStore that keeps each entry in memory. It is safe
// for concurrent use.
type AuditLog struct {
	mu      sync.Mutex
	entries []audit.Entry
}

var _ audit.ServerStore = (*AuditLog)(nil)

// NewAuditLog returns an empty log.
func NewAuditLog() *AuditLog {
	return &AuditLog{mu: sync.Mutex{}, entries: nil}
}

// AppendServer validates e, keeps it, and returns it with its sequence.
func (l *AuditLog) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	if err := e.Validate(); err != nil {
		var none audit.Entry

		return none, fmt.Errorf("append the test audit entry: %w", err)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	e.Sequence = int64(len(l.entries)) + 1
	e.At = e.At.UTC().Truncate(time.Millisecond)
	l.entries = append(l.entries, e)

	return e, nil
}

// Entries returns a copy of the kept entries, oldest first.
func (l *AuditLog) Entries() []audit.Entry {
	l.mu.Lock()
	defer l.mu.Unlock()

	out := make([]audit.Entry, len(l.entries))
	copy(out, l.entries)

	return out
}
