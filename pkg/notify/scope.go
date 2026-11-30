package notify

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Scope names the holder of a notification row: a namespace, by its stable
// ID with its name as a label for people, or the installation scope
// audit.ServerScope. The ID decides which rows a namespace reaches. A name
// is never a key: a namespace that is deleted and made again under the same
// name gets a new ID, so the rows of the old namespace never reach it.
//
// The zero Scope is invalid and fails Validate. NewNamespaceScope and
// ServerScope make a valid value.
type Scope struct {
	id   namespace.ID
	name namespace.Name
}

// NewNamespaceScope returns the scope of the namespace id with the display
// name name. The ID is the key. The name is a label for people: it goes to
// the API answers, the webhook payload and the chat message.
func NewNamespaceScope(id namespace.ID, name namespace.Name) Scope {
	return Scope{id: id, name: name}
}

// ServerScope returns the scope of the installation: the rows of the server
// scope, which no namespace reaches.
func ServerScope() Scope {
	return Scope{id: namespace.ID(audit.ServerScope), name: audit.ServerScope}
}

// StoredScope returns the scope of a row that a store read: the
// installation scope for the installation ID, and a namespace scope for a
// namespace ID. name is the display name that the store read from the
// namespace row; it is empty when the row is gone. The ID stays the key.
func StoredScope(id, name string) Scope {
	if id == audit.ServerScope.String() {
		return ServerScope()
	}

	return NewNamespaceScope(namespace.ID(id), namespace.Name(name))
}

// ID returns the stable ID that keys the rows of the scope. It is
// audit.ServerScope for the installation scope.
func (s Scope) ID() namespace.ID { return s.id }

// Name returns the display name of the scope: the namespace name, or
// audit.ServerScope. It is empty for a stored row whose namespace row is
// gone: such a row reaches no namespace.
func (s Scope) Name() namespace.Name { return s.name }

// String returns the display name of the scope. A scope with no name shows
// its ID, which no live namespace has.
func (s Scope) String() string {
	if s.name == "" {
		return s.id.String()
	}

	return s.name.String()
}

// IsZero reports whether s is the zero Scope, which names no row.
func (s Scope) IsZero() bool { return s.id == "" && s.name == "" }

// IsServer reports whether s is the scope of the installation.
func (s Scope) IsServer() bool { return s.id == namespace.ID(audit.ServerScope) }

// SameID reports whether s and other key the same rows. It compares the ID
// only: the display name is a label for people and never decides a match.
func (s Scope) SameID(other Scope) bool { return s.id == other.id }

// Validate returns ErrInvalid for the zero scope, for the installation
// scope with another name, and for a namespace scope with an ID that
// namespace.ParseID refuses or a name that namespace.ParseName refuses. An
// empty name is valid: it is the row of a namespace that is gone, and such
// a row reaches no namespace.
func (s Scope) Validate() error {
	switch {
	case s.IsZero():
		return fmt.Errorf("%w: a scope names a namespace ID or %s", ErrInvalid, audit.ServerScope)
	case s.IsServer():
		if s.name != audit.ServerScope {
			return fmt.Errorf("%w: the server scope has the name %s", ErrInvalid, audit.ServerScope)
		}

		return nil
	}

	if _, err := namespace.ParseID(s.id.String()); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if s.name != "" {
		if _, err := namespace.ParseName(s.name.String()); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}

	return nil
}

// Denial is one refused notification operation, as the audit log records
// it. Actor names the principal whose operation was refused, and Reason
// says why. A Denial never holds a secret, a URL or an address.
type Denial struct {
	At       time.Time
	Scope    Scope
	Actor    string
	Action   string
	Object   string
	ObjectID string
	Reason   string
}

// Entry returns the audit entry of the denial: a security entry with the
// outcome denied, in the namespace of the scope.
func (d Denial) Entry() audit.Entry {
	return audit.Entry{
		At:            d.At,
		Namespace:     d.Scope.Name(),
		Subject:       d.Actor,
		IDPSubject:    "",
		TokenID:       "",
		Action:        d.Action,
		Object:        d.Object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindSecurity,
		Outcome:       audit.OutcomeDenied,
		RequestID:     "",
		ObjectID:      d.ObjectID,
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        d.Reason,
		Origin:        nil,
	}
}

// DenialWriter writes the audit entry of a refused notification operation.
// A nil writer is not allowed: a function that takes one returns ErrInvalid
// for a refusal when the writer is nil. The caller must stop the operation
// when the write fails: a refusal without its record is not allowed.
type DenialWriter func(ctx context.Context, e audit.Entry) error

// ReasonFenceMismatch is the reason of a store refusal: the fence names
// another ID than the namespace of the row, so the row belongs to a namespace
// that was deleted and made again under the same name.
const ReasonFenceMismatch = "the fence names another ID than the scope of the row"

// ActionStoreWrite is the action of the denial entry of a refused store
// write that carries no audit entry of its own: an append to the outbox, a
// cursor move, an enqueue, a claim or the record of an attempt. The server
// makes these writes, so the actor of that entry is the server.
const ActionStoreWrite = "notification:write"
