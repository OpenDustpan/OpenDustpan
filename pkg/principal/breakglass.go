package principal

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// breakGlassSet holds two counts of working break-glass accounts, as one
// write knows them: a count before the change, and the count that the change
// leaves. The meaning of the counts depends on the write:
//   - A restore passes the two counts of the scope, which it reads from the
//     live and the staged data.
//   - A disable or a delete reads the scope in its transaction. "before" is
//     the enabled flag of its target (0 or 1), and "after" is the count of the
//     other enabled accounts of the scope of the target.
type breakGlassSet struct {
	before int64
	after  int64
}

// newBreakGlassSet returns the set of one scope from the count of its working
// break-glass accounts before a change and the count that the change leaves.
func newBreakGlassSet(before, after int64) breakGlassSet {
	return breakGlassSet{before: before, after: after}
}

// requireNotLast returns ErrNoWorkingBreakGlass when a disable or a delete
// would end the last enabled account of its scope: the set held an account,
// and the change leaves none.
func (s breakGlassSet) requireNotLast() error {
	if s.before > 0 && s.after < 1 {
		return ErrNoWorkingBreakGlass
	}

	return nil
}

// requireFloor returns ErrNoWorkingBreakGlass when a restore lowers the count
// of working accounts of the scope below FloorWorkingPaths. A change that does
// not lower the count is allowed, even below the floor, so that an
// installation can recover.
func (s breakGlassSet) requireFloor() error {
	if s.after < s.before && s.after < FloorWorkingPaths {
		return ErrNoWorkingBreakGlass
	}

	return nil
}

// endReader reads, in the transaction of a disable or a delete, the enabled
// break-glass persons of the scope of its target. The generated queries of the
// SQL adapters implement it. A scope is the namespace of the target: the
// installation (an empty namespace) or one namespace.
type endReader interface {
	// CountEnabledBreakGlassTarget returns 1 when id is an enabled break-glass
	// person, in any scope, and 0 otherwise.
	CountEnabledBreakGlassTarget(ctx context.Context, id string) (int64, error)
	// CountOtherEnabledBreakGlassInScope returns the number of the enabled
	// break-glass persons of the same namespace as id, other than id.
	CountOtherEnabledBreakGlassInScope(ctx context.Context, id string) (int64, error)
}

// Side names the data that a swap reader reads in a restore swap.
type Side int

const (
	// SideBefore is the data that is live before the swap.
	SideBefore Side = iota + 1
	// SideAfter is the data that the swap leaves live.
	SideAfter
)

// swapReader reads, in the swap transaction of a restore, the break-glass
// accounts of one side of the swap. Each SQL adapter builds it from the
// queries of that transaction.
type swapReader interface {
	// BreakGlassScopes returns the namespaces that hold a break-glass person on
	// the side. The installation is no row: its scope is the empty namespace.
	BreakGlassScopes(ctx context.Context, side Side) ([]namespace.Name, error)
	// WorkingInScope returns the count of the working break-glass accounts of
	// the scope ns on the side. An empty ns is the installation.
	WorkingInScope(ctx context.Context, side Side, ns namespace.Name) (int64, error)
}

// writeReader reads, in the transaction of a write that can lower the count
// of working break-glass accounts (the revoke of a grant), the count of one
// scope. The SQL adapters implement it with the query of their transaction.
type writeReader interface {
	// CountWorkingInScope returns the count of the working break-glass
	// accounts of the scope ns, read in the transaction of the write. An empty
	// ns is the installation.
	CountWorkingInScope(ctx context.Context, ns namespace.Name) (int64, error)
}

// BreakGlassChange is one write that the break-glass rules check: the disable or the
// delete of an account, the swap of a restore, or another write that can lower
// the working count. It holds a reader and no
// count: each count comes from the reader that the adapter passes, which
// reads in the transaction of the write.
type BreakGlassChange struct {
	end  endReader
	id   string
	swap swapReader

	// write reads the count of the scope writeScope for a write that can lower
	// it. before holds the count that the first Enforce read.
	write      writeReader
	writeScope namespace.Name

	// before holds the counts that the first Enforce of a swap read, and
	// scopes holds their order. phase is the number of calls of Enforce.
	before map[namespace.Name]int64
	scopes []namespace.Name
	phase  int
}

// NewBreakGlassChange returns a change for the SQL adapters. For the disable or
// the delete of the account id, pass end and no swap: end reads in the
// transaction of the write. For a restore swap, pass swap and no end, and an
// empty id. The readers are unexported interfaces, so no exported type reads
// or returns a count. Only the adapters call this function.
func NewBreakGlassChange(end endReader, id string, swap swapReader) *BreakGlassChange {
	return &BreakGlassChange{
		end:        end,
		id:         id,
		swap:       swap,
		before:     nil,
		scopes:     nil,
		phase:      0,
		write:      nil,
		writeScope: "",
	}
}

// NewBreakGlassWrite returns the change of one write that can lower the count
// of working break-glass accounts of the scope ns, for example the revoke of a
// grant that makes an account work. An empty ns is the installation. The
// adapter calls Enforce two times in the transaction of its write: before the
// write, and after it. The second call returns ErrNoWorkingBreakGlass when the
// write lowers the count below FloorWorkingPaths. A nil reader fails closed
// with ErrBreakGlassUnavailable.
func NewBreakGlassWrite(r writeReader, ns namespace.Name) *BreakGlassChange {
	return &BreakGlassChange{
		end: nil, id: "", swap: nil, write: r, writeScope: ns,
		before: nil, scopes: nil, phase: 0,
	}
}

// Enforce counts the scope rows in the transaction of the write and refuses the
// change that the rules do not allow. It is the one entry point of the
// adapters. It takes no count.
//
//   - For a change with an end reader, Enforce returns ErrNoWorkingBreakGlass when the target is an
//     enabled break-glass person and no other enabled one of its namespace
//     remains. It returns nil for an account that is not one. The call may come
//     after the conditional write of the adapter, which refuses the same change
//     in its own statement.
//   - For a change that NewBreakGlassWrite made, call Enforce two times in the
//     transaction of the write: before the write, to read the count, and after
//     it. The second call returns ErrNoWorkingBreakGlass when the write
//     lowers the count below FloorWorkingPaths. A write that does not lower
//     the count passes, so that an installation below the floor can recover.
//   - For a change with a swap reader, call Enforce two times in the swap transaction: before the
//     swap, to read the counts of SideBefore, and after it, to read the counts
//     of SideAfter. The second call returns ErrNoWorkingBreakGlass when the swap
//     lowers the working count of a scope below FloorWorkingPaths. A third call
//     is an error.
//
// Enforce fails closed: a failed read, a negative count and a nil change return
// an error, and never a pass.
//
// Defense in depth: the conditional write of the adapter refuses the same
// disable or delete in its own statement. Enforce counts the scope again, so
// it does not rely on that write or on the order of the call.
func Enforce(ctx context.Context, c *BreakGlassChange) error {
	switch {
	case c == nil:
		return fmt.Errorf("check the break-glass rules: no change: %w", ErrBreakGlassUnavailable)
	case c.end != nil:
		return c.enforceEnd(ctx)
	case c.swap != nil:
		return c.enforceSwap(ctx)
	case c.write != nil:
		return c.enforceWrite(ctx)
	default:
		return fmt.Errorf("check the break-glass rules: no reader: %w", ErrBreakGlassUnavailable)
	}
}

// enforceEnd builds the set of a disable or a delete from the rows of the scope
// of its target and applies the rule of the last account.
func (c *BreakGlassChange) enforceEnd(ctx context.Context) error {
	enabled, err := c.end.CountEnabledBreakGlassTarget(ctx, c.id)
	if err != nil {
		return fmt.Errorf("select break-glass principal: %w", err)
	}

	others, err := c.end.CountOtherEnabledBreakGlassInScope(ctx, c.id)
	if err != nil {
		return fmt.Errorf("count the other enabled break-glass principals of the scope: %w", err)
	}

	// Defense in depth: the SQL counts never return a negative number. This
	// check stays so that a broken reader cannot pass the rule of the last
	// account or pose as its refusal. It does not rely on the query or on the
	// conditional write of the adapter.
	if enabled < 0 || others < 0 {
		return fmt.Errorf("read the break-glass counts: count %d or %d is negative: %w",
			enabled, others, ErrBreakGlassUnavailable)
	}

	return newBreakGlassSet(enabled, others).requireNotLast()
}

// enforceWrite reads the count of the scope of a write. The first call keeps
// the count before the write. The second applies the floor to the count after
// it.
func (c *BreakGlassChange) enforceWrite(ctx context.Context) error {
	c.phase++

	switch c.phase {
	case phaseBefore:
		n, err := c.readWrite(ctx)
		if err != nil {
			return err
		}

		c.before = map[namespace.Name]int64{c.writeScope: n}

		return nil
	case phaseAfter:
		n, err := c.readWrite(ctx)
		if err != nil {
			return err
		}

		if err := newBreakGlassSet(c.before[c.writeScope], n).requireFloor(); err != nil {
			return writeFloorError(c.writeScope, err)
		}

		return nil
	default:
		return fmt.Errorf("check the break-glass rules: the write is checked %d times: %w",
			c.phase, ErrBreakGlassUnavailable)
	}
}

// readWrite reads the working count of the scope of a write.
func (c *BreakGlassChange) readWrite(ctx context.Context) (int64, error) {
	n, err := c.write.CountWorkingInScope(ctx, c.writeScope)
	if err != nil {
		return 0, fmt.Errorf("read the working break-glass count: %w", err)
	}

	// Defense in depth: the SQL count never returns a negative number. This
	// check stays so that a broken reader cannot pass the floor check. It does
	// not rely on the query.
	if n < 0 {
		return 0, fmt.Errorf("read the working break-glass count: count %d is negative: %w",
			n, ErrBreakGlassUnavailable)
	}

	return n, nil
}

// writeFloorError names the scope of a refused write. The installation is the
// empty namespace.
func writeFloorError(ns namespace.Name, err error) error {
	if ns == "" {
		return fmt.Errorf("the write leaves too few working break-glass accounts: %w", err)
	}

	return fmt.Errorf("the write leaves too few working break-glass accounts: namespace %q: %w", ns, err)
}

// The calls of Enforce on a swap: the first reads the data before the swap and
// the second reads the data after it.
const (
	phaseBefore = 1
	phaseAfter  = 2
)

// enforceSwap reads the counts of every scope for the side of the call.
func (c *BreakGlassChange) enforceSwap(ctx context.Context) error {
	c.phase++

	switch c.phase {
	case phaseBefore:
		counts, scopes, err := c.readSwap(ctx, SideBefore, nil)
		if err != nil {
			return err
		}

		c.before, c.scopes = counts, scopes

		return nil
	case phaseAfter:
		after, scopes, err := c.readSwap(ctx, SideAfter, c.scopes)
		if err != nil {
			return err
		}

		for _, ns := range scopes {
			if err := newBreakGlassSet(c.before[ns], after[ns]).requireFloor(); err != nil {
				return scopeFloorError(ns, err)
			}
		}

		return nil
	default:
		return fmt.Errorf("check the break-glass rules: the swap is checked %d times: %w",
			c.phase, ErrBreakGlassUnavailable)
	}
}

// scopeFloorError names the scope of a refused restore. The installation is the
// empty namespace.
func scopeFloorError(ns namespace.Name, err error) error {
	if ns == "" {
		return fmt.Errorf("restore leaves too few working break-glass accounts: %w", err)
	}

	return fmt.Errorf("restore leaves too few working break-glass accounts: namespace %q: %w", ns, err)
}

// readSwap reads the working count of the installation and of each namespace
// that holds a break-glass person on the side, and of each namespace in known.
// The installation comes first. It returns the counts and the scopes in order.
func (c *BreakGlassChange) readSwap(
	ctx context.Context, side Side, known []namespace.Name,
) (map[namespace.Name]int64, []namespace.Name, error) {
	names, err := c.swap.BreakGlassScopes(ctx, side)
	if err != nil {
		return nil, nil, fmt.Errorf("list the namespaces of the break-glass accounts: %w", err)
	}

	scopes := make([]namespace.Name, 0, 1+len(known)+len(names))
	seen := make(map[namespace.Name]bool, 1+len(known)+len(names))

	for _, ns := range append(append([]namespace.Name{""}, known...), names...) {
		if !seen[ns] {
			seen[ns] = true
			scopes = append(scopes, ns)
		}
	}

	counts := make(map[namespace.Name]int64, len(scopes))

	for _, ns := range scopes {
		n, err := c.swap.WorkingInScope(ctx, side, ns)
		if err != nil {
			return nil, nil, fmt.Errorf("read the working break-glass count: %w", err)
		}

		// Defense in depth: the SQL count never returns a negative number.
		// This check stays so that a broken reader cannot pass the floor
		// check. It does not rely on the query.
		if n < 0 {
			return nil, nil, fmt.Errorf("read the working break-glass count: count %d is negative: %w",
				n, ErrBreakGlassUnavailable)
		}

		counts[ns] = n
	}

	return counts, scopes, nil
}
