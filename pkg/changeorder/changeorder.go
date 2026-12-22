// Package changeorder holds the domain values of a change order: one record
// for a change to many units of one namespace. It holds the units of each
// revision, the state, the creator and the closure.
//
// A change order value has unexported fields. NewOrder makes a new value and
// Restore rebuilds a stored one. Both run the same checks, so a value with a
// bad field cannot exist in memory. Next is the one table of transitions,
// and CheckAgent holds the rules of agents.
//
// The package never imports the job package: a change order is an object
// above jobs.
package changeorder

import (
	"crypto/rand"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The limits of change orders.
const (
	// MaxOpenPerNamespace is the most change orders that are not terminal
	// in one namespace.
	MaxOpenPerNamespace = 1000
	// MaxOpenPerUnit is the most change orders that are not terminal that
	// hold one unit.
	MaxOpenPerUnit = 16
	// MaxRevisions is the most revisions of one change order.
	MaxRevisions = 100
	// MaxUnits is the most units of one revision.
	MaxUnits = 100
	// MaxTitle is the longest title, in characters.
	MaxTitle = 200
	// MaxDescription is the longest description, in bytes.
	MaxDescription = 16 << 10
	// MaxReason is the longest reason of a closure, in characters.
	MaxReason = 1000
	// MaxSubject is the longest subject of an actor, in bytes.
	MaxSubject = 300
	// DefaultIdleTimeout is the time with no write after which a change
	// order that is not terminal and not applying expires.
	DefaultIdleTimeout = 30 * 24 * time.Hour
)

// maxIDLength is the longest stable ID of a principal or a unit, in bytes.
const maxIDLength = 100

// idPrefix starts each change order ID.
const idPrefix = "cho-"

// idTextLength is the count of base32 characters after the prefix.
const idTextLength = 26

// ID is the stable, opaque ID of a change order: the prefix "cho-" and 26
// lowercase base32 characters.
type ID string

// NewID returns a new random change order ID.
func NewID() ID {
	return ID(idPrefix + strings.ToLower(rand.Text()))
}

// ParseID returns s as an ID, or an error that wraps ErrInvalid.
func ParseID(s string) (ID, error) {
	text, ok := strings.CutPrefix(s, idPrefix)
	if !ok || len(text) != idTextLength {
		return "", fmt.Errorf("%w: id %q", ErrInvalid, ident.Echo(s))
	}

	for _, c := range text {
		if (c < 'a' || c > 'z') && (c < '2' || c > '7') {
			return "", fmt.Errorf("%w: id %q", ErrInvalid, ident.Echo(s))
		}
	}

	return ID(s), nil
}

// String returns the ID as a plain string.
func (id ID) String() string {
	return string(id)
}

// Actor is a principal that acts on a change order.
type Actor struct {
	// PrincipalID is the stable ID of the principal record. Each check of
	// an author compares it, never the subject.
	PrincipalID string
	// Subject is a copy of the subject of the principal for display. No
	// check reads it.
	Subject string
	// Kind is the kind of the principal record.
	Kind identity.Kind
	// Agent is the reference of the agent that acts for a person. It is
	// empty for a person.
	Agent string
}

// check reports the first bad field of a, with the name field. A stable
// principal ID, a subject and a known kind are needed. An agent is never
// a creator or a closer, so the kind agent and an agent reference fail too.
func (a Actor) check(field string) error {
	if !validPrincipalID(a.PrincipalID) {
		return fmt.Errorf("%w: %s has no valid stable principal ID", ErrInvalid, field)
	}

	if a.Subject == "" || len(a.Subject) > MaxSubject || !utf8.ValidString(a.Subject) || hasControlOrHidden(a.Subject) {
		return fmt.Errorf("%w: %s has no valid subject", ErrInvalid, field)
	}

	if !a.Kind.Known() {
		return fmt.Errorf("%w: %s has no known kind", ErrInvalid, field)
	}

	if a.isAgent() {
		return fmt.Errorf("%w: %s is an agent", ErrInvalid, field)
	}

	return nil
}

// validPrincipalID reports whether id has the form of a stable principal
// ID: the principal prefix and at least one more ID character.
func validPrincipalID(id string) bool {
	return len(id) > len(ident.PrincipalPrefix) &&
		strings.HasPrefix(id, ident.PrincipalPrefix) &&
		ident.Valid(id, maxIDLength)
}

// Closure records the close of a change order.
type Closure struct {
	// By is the author who closed the change order.
	By Actor
	// Reason is the reason that the author gave. It goes to the audit log.
	Reason string
	// At is the time of the close.
	At time.Time
}

// check reports the first bad field of c. An empty reason gives
// ErrReasonRequired.
func (c Closure) check() error {
	if strings.TrimSpace(c.Reason) == "" {
		return ErrReasonRequired
	}

	if utf8.RuneCountInString(c.Reason) > MaxReason || !utf8.ValidString(c.Reason) || hasHiddenExceptNewline(c.Reason) {
		return fmt.Errorf("%w: reason has more than %d characters or a control or hidden character",
			ErrInvalid, MaxReason)
	}

	if c.At.IsZero() {
		return fmt.Errorf("%w: closure has no time", ErrInvalid)
	}

	return c.By.check("closer")
}

// Revision is one plan revision of a change order: its number and its units.
type Revision struct {
	number int
	units  []identity.Object
}

// NewRevision returns revision number of a change order in the namespace
// ns, with the units units. It checks the number and each unit, and
// returns an error that wraps ErrInvalid and names the first bad field.
func NewRevision(ns namespace.Name, number int, units []identity.Object) (Revision, error) {
	if number < 1 || number > MaxRevisions {
		return Revision{}, fmt.Errorf("%w: revision %d is not 1 to %d", ErrInvalid, number, MaxRevisions)
	}

	if err := checkUnits(ns, units); err != nil {
		return Revision{}, err
	}

	return Revision{number: number, units: slices.Clone(units)}, nil
}

// Number returns the number of the revision, from 1.
func (r Revision) Number() int {
	return r.number
}

// Units returns the unit references of the revision, each with its stable
// unit ID, in a new slice.
func (r Revision) Units() []identity.Object {
	return slices.Clone(r.units)
}

func (r Revision) clone() Revision {
	return Revision{number: r.number, units: slices.Clone(r.units)}
}

// checkUnits checks 1 to MaxUnits unit references, each with a stable unit
// ID, in the namespace ns, and each one time. The core never parses the
// tool's own name.
func checkUnits(ns namespace.Name, units []identity.Object) error {
	if len(units) == 0 || len(units) > MaxUnits {
		return fmt.Errorf("%w: units: %d units, want 1 to %d", ErrInvalid, len(units), MaxUnits)
	}

	seen := make(map[string]bool, len(units))
	refs := make(map[string]bool, len(units))

	for i := range units {
		u := &units[i]
		if !u.IsUnit() {
			return fmt.Errorf("%w: units[%d] is not a unit reference", ErrInvalid, i)
		}

		id := u.UnitID()
		if id == "" || !ident.Valid(id, maxIDLength) {
			return fmt.Errorf("%w: units[%d] has no valid stable unit ID", ErrInvalid, i)
		}

		if u.Namespace() != ns {
			return fmt.Errorf("%w: units[%d] is not in namespace %q", ErrInvalid, i, ns)
		}

		if seen[id] || refs[u.String()] {
			return fmt.Errorf("%w: units[%d] is in the list more than one time", ErrInvalid, i)
		}

		seen[id] = true
		refs[u.String()] = true
	}

	return nil
}

// Order is a change order. The zero value is not a valid change order: use
// NewOrder or Restore.
type Order struct {
	id          ID
	ns          namespace.Name
	title       string
	description string
	creator     Actor
	state       State
	version     int64
	current     Revision
	closure     Closure
	closed      bool
	createdAt   time.Time
	updatedAt   time.Time
}

// Input holds the fields of a new change order.
type Input struct {
	// Namespace is the namespace of the change order and of each unit.
	Namespace namespace.Name
	// Title has 1 to MaxTitle characters.
	Title string
	// Description has at most MaxDescription bytes of Markdown.
	Description string
	// Creator is the principal that creates the change order.
	Creator Actor
	// Units holds the units of revision 1, each with its stable unit ID.
	Units []identity.Object
}

// NewOrder returns a new change order in the namespace of in, in the state
// planning, at version 1, with revision 1 that holds units. It returns an
// error that wraps ErrInvalid and names the first bad field: the
// namespace, a title that is not 1 to MaxTitle characters or that holds a
// control or hidden character, a description above MaxDescription bytes, a
// creator with no stable principal ID or that is an agent, 0 or more than
// MaxUnits units, a unit with no stable ID, a unit of another namespace, or
// a unit in the list more than one time.
func NewOrder(in Input, now time.Time) (Order, error) {
	now = now.UTC().Truncate(time.Millisecond)

	rev, err := NewRevision(in.Namespace, 1, in.Units)
	if err != nil {
		return Order{}, err
	}

	o := Order{
		id:          NewID(),
		ns:          in.Namespace,
		title:       in.Title,
		description: in.Description,
		creator:     in.Creator,
		state:       StatePlanning,
		version:     1,
		current:     rev,
		closure:     Closure{By: Actor{PrincipalID: "", Subject: "", Kind: "", Agent: ""}, Reason: "", At: time.Time{}},
		closed:      false,
		createdAt:   now,
		updatedAt:   now,
	}

	if err := o.check(); err != nil {
		return Order{}, err
	}

	return o, nil
}

// Record holds the stored fields of a change order. An adapter fills it
// from a row and calls Restore.
type Record struct {
	// Input holds the namespace, the title, the description, the creator
	// and the units of the current revision.
	Input

	ID       ID
	State    State
	Version  int64
	Revision int
	// Closure is the closure, or nil when the change order is not closed.
	Closure   *Closure
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Restore rebuilds a stored change order. It runs the checks of NewOrder,
// and checks the ID, the state, the version, the revision number and the
// closure. A record that fails a check gives an error that wraps
// ErrInvalid, and no value.
func Restore(r Record) (Order, error) {
	if _, err := ParseID(r.ID.String()); err != nil {
		return Order{}, err
	}

	rev, err := NewRevision(r.Namespace, r.Revision, r.Units)
	if err != nil {
		return Order{}, err
	}

	o := Order{
		id:          r.ID,
		ns:          r.Namespace,
		title:       r.Title,
		description: r.Description,
		creator:     r.Creator,
		state:       r.State,
		version:     r.Version,
		current:     rev,
		closure:     Closure{By: Actor{PrincipalID: "", Subject: "", Kind: "", Agent: ""}, Reason: "", At: time.Time{}},
		closed:      false,
		createdAt:   r.CreatedAt.UTC(),
		updatedAt:   r.UpdatedAt.UTC(),
	}

	if r.Closure != nil {
		o.closure = *r.Closure
		o.closure.At = o.closure.At.UTC()
		o.closed = true
	}

	if err := o.check(); err != nil {
		return Order{}, err
	}

	return o, nil
}

// ID returns the ID of the change order.
func (o Order) ID() ID { return o.id }

// Namespace returns the namespace of the change order.
func (o Order) Namespace() namespace.Name { return o.ns }

// Title returns the title.
func (o Order) Title() string { return o.title }

// Description returns the description, in Markdown.
func (o Order) Description() string { return o.description }

// Creator returns the principal that created the change order.
func (o Order) Creator() Actor { return o.creator }

// Authors returns the authors of the change order, in a new slice. Only
// an author closes it.
func (o Order) Authors() []Actor { return []Actor{o.creator} }

// State returns the state.
func (o Order) State() State { return o.state }

// Version returns the version. Each write adds 1.
func (o Order) Version() int64 { return o.version }

// Current returns the current revision.
func (o Order) Current() Revision { return o.current.clone() }

// Closure returns the closure and true when the change order is closed.
func (o Order) Closure() (Closure, bool) { return o.closure, o.closed }

// CreatedAt returns the time of the create, in UTC.
func (o Order) CreatedAt() time.Time { return o.createdAt }

// UpdatedAt returns the time of the last write, in UTC.
func (o Order) UpdatedAt() time.Time { return o.updatedAt }

// ExpiresAt returns the time at which the change order expires when it
// sees no write, and false for a terminal state.
func (o Order) ExpiresAt() (time.Time, bool) {
	if o.state.Terminal() {
		return time.Time{}, false
	}

	return o.updatedAt.Add(DefaultIdleTimeout), true
}

// Record returns the stored fields of o. An adapter stores them, and
// Restore rebuilds the same value from them.
func (o Order) Record() Record {
	var closure *Closure
	if o.closed {
		c := o.closure
		closure = &c
	}

	return Record{
		Namespace: o.ns, Title: o.title, Description: o.description, Creator: o.creator,
		Units: o.current.Units(),
		ID:    o.id, State: o.state, Version: o.version, Revision: o.current.number, Closure: closure,
		CreatedAt: o.createdAt, UpdatedAt: o.updatedAt,
	}
}

// check reports the first bad field of o.
func (o Order) check() error {
	if _, err := namespace.ParseName(o.ns.String()); err != nil {
		return fmt.Errorf("%w: namespace: %w", ErrInvalid, err)
	}

	if err := checkTitle(o.title); err != nil {
		return err
	}

	if len(o.description) > MaxDescription || !utf8.ValidString(o.description) ||
		strings.ContainsRune(o.description, 0) {
		return fmt.Errorf("%w: description has more than %d bytes or is not valid text", ErrInvalid, MaxDescription)
	}

	if err := o.creator.check("creator"); err != nil {
		return err
	}

	return o.checkState()
}

// checkState reports the first bad field of the state, the version, the
// times and the closure of o.
func (o Order) checkState() error {
	if !o.state.Known() {
		return fmt.Errorf("%w: state %q is not known", ErrInvalid, o.state)
	}

	if o.version < 1 {
		return fmt.Errorf("%w: version %d is below 1", ErrInvalid, o.version)
	}

	if o.createdAt.IsZero() || o.updatedAt.Before(o.createdAt) {
		return fmt.Errorf("%w: times are not valid", ErrInvalid)
	}

	if o.closed != (o.state == StateClosed) {
		return fmt.Errorf("%w: closure does not agree with state %q", ErrInvalid, o.state)
	}

	if o.closed {
		if err := o.closure.check(); err != nil {
			return fmt.Errorf("closure: %w", err)
		}
	}

	return nil
}

// isAuthor reports whether the principal with the stable ID id is an
// author. The creator is the only author until an attach adds others.
func (o Order) isAuthor(id string) bool {
	return id != "" && slices.ContainsFunc(o.Authors(), func(a Actor) bool { return a.PrincipalID == id })
}

// checkTitle checks 1 to MaxTitle characters of valid text with no control
// or hidden character.
func checkTitle(t string) error {
	if !utf8.ValidString(t) {
		return fmt.Errorf("%w: title is not valid text", ErrInvalid)
	}

	n := utf8.RuneCountInString(t)
	if n == 0 || n > MaxTitle || strings.TrimSpace(t) == "" {
		return fmt.Errorf("%w: title has %d characters, want 1 to %d", ErrInvalid, n, MaxTitle)
	}

	if hasControlOrHidden(t) {
		return fmt.Errorf("%w: title has a control or hidden character", ErrInvalid)
	}

	return nil
}

// hasControlOrHidden reports a control or hidden character in s.
func hasControlOrHidden(s string) bool {
	return ident.HasHidden(s)
}

// hasHiddenExceptNewline reports a control or hidden character in s other
// than a newline.
func hasHiddenExceptNewline(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return ident.IsHiddenRuneExcept(r, '\n') })
}
