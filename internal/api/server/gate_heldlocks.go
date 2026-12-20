package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// UnitLocks reads the units of a namespace with the lock that a tool holds on
// each one. inventory.Reader meets it.
type UnitLocks interface {
	// ListUnits returns the units of ns. A unit with a held tool lock has a
	// Lock that is not nil.
	ListUnits(ctx context.Context, ns namespace.Name) ([]inventory.Entry, error)
}

// heldLock is a tool lock on a unit in the scope of a gate.
type heldLock struct {
	unitID    string
	tool      string
	namespace namespace.Name
	name      string
	holder    string
	since     time.Time
}

// line returns the text of the lock in the audit entry of a save.
func (l heldLock) line() string {
	return l.tool + ":" + l.namespace.String() + "/" + l.name + " (" + l.unitID + ") held by " + l.holder +
		" since " + l.since.UTC().Format(time.RFC3339)
}

// heldLocksError is the refusal of a save of a gate while tool locks are held
// on units in its scope, when the request does not accept them.
type heldLocksError struct {
	locks []heldLock
}

func (e *heldLocksError) Error() string {
	held := "1 lock is held"
	if len(e.locks) != 1 {
		held = strconv.Itoa(len(e.locks)) + " locks are held"
	}

	return held + " on units in the scope of the gate. " +
		"A held lock is not changed by the gate. Send acceptHeldLocks true to save the gate"
}

// heldLocksProblem returns the answer of err: 409 with the code
// gate.held-locks and each held lock, or false for another error.
func heldLocksProblem(err error) (problem.Problem, bool) {
	held, ok := errors.AsType[*heldLocksError](err)
	if !ok {
		var none problem.Problem

		return none, false
	}

	p := problem.New(http.StatusConflict, errcode.GateHeldLocks, held.Error())
	p.HeldLocks = make([]problem.HeldLock, 0, len(held.locks))

	for _, l := range held.locks {
		p.HeldLocks = append(p.HeldLocks, problem.HeldLock{
			UnitID: l.unitID, Tool: l.tool, Namespace: l.namespace.String(), Name: l.name, Holder: l.holder,
			Since: l.since.UTC().Format(time.RFC3339),
		})
	}

	return p, true
}

// heldLockLines returns the line of each lock, for the audit entry.
func heldLockLines(locks []heldLock) []string {
	if len(locks) == 0 {
		return nil
	}

	lines := make([]string, 0, len(locks))
	for _, l := range locks {
		lines = append(lines, l.line())
	}

	return lines
}

// heldLocksOf returns the tool locks that are held on units in the scope of
// g. A held lock was taken under the gates of its time, and a new gate does
// not change it: the holder can write state under it until it ends. So a
// save of a gate at state.write reads the held locks. A gate at another
// decision point does not meet a held lock, so its save reads no lock. It
// returns an error that wraps gate.ErrUnavailable when the locks cannot be
// read: fail closed.
func (h *Handler) heldLocksOf(ctx context.Context, g gate.Gate) ([]heldLock, error) {
	if g.DecisionPoint != gate.PointStateWrite {
		return nil, nil
	}

	locks, err := h.heldLocksIn(ctx, g.Scope)
	if err != nil {
		return nil, fmt.Errorf("%w: read the locks that are held in the scope of the gate: %w",
			gate.ErrUnavailable, err)
	}

	return locks, nil
}

// errNoUnitLocks reports a server with no reader of the unit locks.
var errNoUnitLocks = errors.New("no reader of the unit locks is configured")

// heldLocksIn returns the tool locks that are held on the units of scope,
// ordered by namespace, tool and name. The scopes of a blueprint and of a
// profile hold no unit at state.write, so they have no held lock.
func (h *Handler) heldLocksIn(ctx context.Context, scope gate.Scope) ([]heldLock, error) {
	if scope.Level() == gate.LevelBlueprint || scope.Level() == gate.LevelProfile {
		return nil, nil
	}

	if h.unitLocks == nil {
		return nil, errNoUnitLocks
	}

	namespaces, err := h.namespacesOf(ctx, scope)
	if err != nil {
		return nil, err
	}

	var locks []heldLock

	for _, ns := range namespaces {
		entries, listErr := h.unitLocks.ListUnits(ctx, ns)
		if listErr != nil {
			return nil, fmt.Errorf("list the units of %s: %w", ns, listErr)
		}

		for i := range entries {
			if entries[i].Lock == nil || !inScope(scope, &entries[i]) {
				continue
			}

			locks = append(locks, heldLock{
				unitID: entries[i].UnitID, tool: entries[i].Tool, namespace: entries[i].Namespace,
				name: entries[i].Name, holder: entries[i].Lock.Holder, since: entries[i].Lock.Since,
			})
		}
	}

	slices.SortFunc(locks, func(a, b heldLock) int {
		return cmp.Or(cmp.Compare(a.namespace, b.namespace), cmp.Compare(a.tool, b.tool), cmp.Compare(a.name, b.name))
	})

	return locks, nil
}

// namespacesOf returns the namespaces whose units scope can hold.
func (h *Handler) namespacesOf(ctx context.Context, scope gate.Scope) ([]namespace.Name, error) {
	if scope.Level() != gate.LevelInstallation {
		return []namespace.Name{scope.Namespace()}, nil
	}

	if h.namespaces == nil {
		return nil, errNoUnitLocks
	}

	all, err := h.namespaces.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the namespaces: %w", err)
	}

	names := make([]namespace.Name, 0, len(all))
	for _, ns := range all {
		names = append(names, ns.Name)
	}

	return names, nil
}

// inScope reports whether the unit of e is in scope. It compares the unit by
// its stable ID when the scope carries one, else by its tool and name.
func inScope(scope gate.Scope, e *inventory.Entry) bool {
	if e.Namespace != scope.Namespace() && scope.Level() != gate.LevelInstallation {
		return false
	}

	switch scope.Level() {
	case gate.LevelBlueprint, gate.LevelProfile:
		return false
	case gate.LevelCollection:
		return e.Collection != "" && e.Collection == scope.Collection()
	case gate.LevelUnit:
		return unitInScope(scope, e)
	case gate.LevelInstallation, gate.LevelNamespace:
		return true
	default:
		// Defense in depth: a new level of scope counts every unit of its
		// namespace, so a save never misses a held lock for a scope that this
		// code does not know.
		return e.Namespace == scope.Namespace()
	}
}

// unitInScope reports whether e is the unit of the unit scope scope. It
// compares the stable ID when the scope carries one, else the tool and the
// name.
func unitInScope(scope gate.Scope, e *inventory.Entry) bool {
	unit, ok := scope.Unit()
	if !ok {
		return false
	}

	if id := unit.UnitID(); id != "" {
		return id == e.UnitID
	}

	return unit.Tool() == e.Tool && unit.UnitName() == e.Name
}
