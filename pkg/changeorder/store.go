package changeorder

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The page sizes of a list.
const (
	// DefaultPageSize is the page size of a filter with a page size of 0.
	DefaultPageSize = 50
	// MaxPageSize is the largest page size of a filter.
	MaxPageSize = 100
)

// Store is the persistence port of change orders. Each write takes the
// fence of the namespace and checks it in its transaction, and appends its
// audit entries in the same transaction. A change order is never in the
// server scope, so a zero fence is refused. An error changes nothing. When
// ctx carries an idempotency.Completion, a create and a close store the
// answer of the request with Completion.Finish as the last step of their
// transaction, with the change order that they return as the result.
type Store interface {
	// CreateChangeOrder stores o in planning with revision 1 and version 1.
	// ErrInvalid for another state, revision or version, a bad field, a zero
	// fence, a fence of another namespace, an audit entry of another
	// namespace, or a unit ID that is not a unit of the namespace of the
	// fence (also a deleted unit). ErrLimit above MaxOpenPerNamespace or
	// MaxOpenPerUnit. namespace.ErrFenced for a stale fence.
	CreateChangeOrder(ctx context.Context, o Order, w Fenced) (Order, error)
	// GetChangeOrder reads one change order. ErrNotFound for an unknown ID. ErrInvalid
	// for a stored row that fails the checks of Restore: the store serves
	// no part of it.
	GetChangeOrder(ctx context.Context, id ID) (Order, error)
	// ListChangeOrders reads one page, in the order of the create time and then the ID.
	// ErrInvalid for a bad filter, a page size above MaxPageSize, or a page
	// token that the store did not make or that names another namespace.
	ListChangeOrders(ctx context.Context, q Filter) (Page, error)
	// CloseChangeOrder ends the change order closed with c, when its stored version is
	// version. ErrNotFound for an unknown ID or a fence of another
	// namespace. ErrConflict for another version. ErrReasonRequired,
	// ErrInvalid, ErrAgentDenied, ErrNotAuthor, ErrApplying and ErrFinished
	// from Order.Close. namespace.ErrFenced for a stale fence.
	CloseChangeOrder(ctx context.Context, id ID, c Closure, version int64, w Fenced) (Order, error)
	// ExpireChangeOrder ends an idle change order expired. It checks the version that
	// its own transaction read. ErrTransition for a write after now minus
	// DefaultIdleTimeout, or in applying. ErrFinished for a terminal state.
	// ErrNotFound for an unknown ID or a fence of another namespace.
	// namespace.ErrFenced for a stale fence.
	ExpireChangeOrder(ctx context.Context, id ID, now time.Time, w Fenced) (Order, error)
}

// Fenced holds the fence and the audit entries of one write. The store
// checks the fence and appends the entries in the transaction of the write.
type Fenced struct {
	// Fence is the fence of the namespace of the change order.
	Fence namespace.Fence
	// Entries are the audit entries of the write, each of the namespace of
	// the fence. A write needs at least one.
	Entries []audit.Entry
}

// Filter selects the change orders of one list.
type Filter struct {
	// Namespace is the namespace of the change orders. It is needed.
	Namespace namespace.Name
	// States keeps the change orders in one of these states. Empty keeps
	// each state.
	States []State
	// Unit keeps the change orders whose current revision holds the unit
	// with this stable ID. Empty keeps each one.
	Unit string
	// Author keeps the change orders with an author of this stable
	// principal ID. Empty keeps each one.
	Author string
	// PageSize is 1 to MaxPageSize. 0 gives DefaultPageSize.
	PageSize int
	// PageToken is the NextPageToken of the page before, or empty for the
	// first page.
	PageToken string
}

// Page is one page of a list.
type Page struct {
	// Orders holds the change orders of the page.
	Orders []Order
	// NextPageToken reads the next page. It is empty on the last page.
	NextPageToken string
}

// Check reports the first bad field of q with ErrInvalid, and returns the
// effective page size.
func (q Filter) Check() (int, error) {
	if _, err := namespace.ParseName(q.Namespace.String()); err != nil {
		return 0, fmt.Errorf("%w: namespace: %w", ErrInvalid, err)
	}

	for _, s := range q.States {
		if !s.Known() {
			return 0, fmt.Errorf("%w: state %q is not known", ErrInvalid, ident.Echo(string(s)))
		}
	}

	if q.Unit != "" && !ident.Valid(q.Unit, maxIDLength) {
		return 0, fmt.Errorf("%w: unit %q is not a unit ID", ErrInvalid, ident.Echo(q.Unit))
	}

	if q.Author != "" && !validPrincipalID(q.Author) {
		return 0, fmt.Errorf("%w: author %q is not a principal ID", ErrInvalid, ident.Echo(q.Author))
	}

	switch {
	case q.PageSize == 0:
		return DefaultPageSize, nil
	case q.PageSize < 0 || q.PageSize > MaxPageSize:
		return 0, fmt.Errorf("%w: page size %d is not 1 to %d", ErrInvalid, q.PageSize, MaxPageSize)
	default:
		return q.PageSize, nil
	}
}

// Cursor returns the cursor of the page token of q, for a list of the
// namespace with the stable ID namespaceID, and false for the first page.
// It gives ErrInvalid as ParsePageToken does.
func (q Filter) Cursor(namespaceID string) (Cursor, bool, error) {
	if q.PageToken == "" {
		return Cursor{NamespaceID: namespaceID, CreatedAtMs: 0, ID: ""}, false, nil
	}

	c, err := ParsePageToken(q.PageToken, namespaceID)
	if err != nil {
		return Cursor{}, false, err
	}

	return c, true, nil
}

// Cursor is the position after the last change order of a page: its
// namespace ID, its create time and its ID.
type Cursor struct {
	// NamespaceID is the stable ID of the namespace of the list.
	NamespaceID string
	// CreatedAtMs is the create time of the last change order, in Unix
	// milliseconds.
	CreatedAtMs int64
	// ID is the ID of the last change order.
	ID ID
}

// pageTokenVersion starts each page token, so that a later form differs.
const pageTokenVersion = "co1"

// maxPageToken is the longest page token, in bytes.
const maxPageToken = 512

// PageToken returns the opaque page token of c. Each adapter makes its
// tokens with it.
func (c Cursor) PageToken() string {
	raw := strings.Join(
		[]string{pageTokenVersion, c.NamespaceID, strconv.FormatInt(c.CreatedAtMs, 10), c.ID.String()},
		"|",
	)

	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// ParsePageToken returns the cursor of the page token tok of a list of the
// namespace with the stable ID namespaceID. A token that does not parse as
// one that PageToken makes, or that names another namespace, gives
// ErrInvalid.
func ParsePageToken(tok, namespaceID string) (Cursor, error) {
	bad := fmt.Errorf("%w: the page token is not a token of this list", ErrInvalid)

	if tok == "" || len(tok) > maxPageToken {
		return Cursor{}, bad
	}

	raw, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil {
		return Cursor{}, bad
	}

	parts := strings.Split(string(raw), "|")
	if len(parts) != 4 || parts[0] != pageTokenVersion {
		return Cursor{}, bad
	}

	ms, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || ms < 0 {
		return Cursor{}, bad
	}

	id, err := ParseID(parts[3])
	if err != nil {
		return Cursor{}, bad
	}

	if parts[1] == "" || parts[1] != namespaceID {
		return Cursor{}, fmt.Errorf("%w: the page token is of another namespace", ErrInvalid)
	}

	return Cursor{NamespaceID: parts[1], CreatedAtMs: ms, ID: id}, nil
}

// CheckWrite checks the fence and the audit entries of the write w on a
// change order of the namespace ns. A zero fence or a fence of another namespace
// gives ErrInvalid, and an entry that does not pass audit.Entry.Validate or
// that names another namespace gives ErrInvalid. Each adapter calls it
// before its transaction.
func CheckWrite(ns namespace.Name, w Fenced) error {
	f, entries := w.Fence, w.Entries

	if f.Namespace == "" {
		return fmt.Errorf("%w: a change order write needs the fence of its namespace", ErrInvalid)
	}

	if f.Namespace != ns {
		return fmt.Errorf("%w: the fence names namespace %q, the change order %q", ErrInvalid, f.Namespace, ns)
	}

	if len(entries) == 0 {
		return fmt.Errorf("%w: a change order write needs its audit entry", ErrInvalid)
	}

	for i := range entries {
		if err := entries[i].Validate(); err != nil {
			return fmt.Errorf("%w: audit entry %d: %w", ErrInvalid, i, err)
		}

		if entries[i].Namespace != ns {
			return fmt.Errorf("%w: audit entry %d names namespace %q", ErrInvalid, i, entries[i].Namespace)
		}
	}

	return nil
}
