package selfservicestore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// The tools whose units a request can make.
const (
	toolPulumi   = "pulumi"
	toolOpenTofu = "opentofu"
)

// UnitTx is the part of a transaction that makes a unit. Each dialect implements
// it with the row writes of its tools.
type UnitTx interface {
	// Now returns the time of the database.
	Now(ctx context.Context) (time.Time, error)
	// CreateStack writes an empty stack, its inventory entry and its membership
	// of the collection of m. It returns stack.ErrAlreadyExists for a name in use.
	CreateStack(ctx context.Context, st stack.Stack, m collection.Move, e audit.Entry) error
	// CreateWorkspace writes an empty workspace as CreateStack writes a stack. It
	// returns workspace.ErrAlreadyExists for a name in use.
	CreateWorkspace(ctx context.Context, w workspace.Workspace, m collection.Move, e audit.Entry) error
	// Append appends the audit entries.
	Append(ctx context.Context, e []audit.Entry) error
}

// MakeUnit is selfservice.UnitTx.Provision for both tools, on the transaction tx
// of fence. It writes the empty unit, puts it in the collection of p and appends
// the entry of p with the ID of the new unit. It always makes a unit: the store
// does not call it for a request that has one.
func MakeUnit(
	ctx context.Context, tx UnitTx, fence namespace.Fence, p *selfservice.Provision,
) (identity.Object, error) {
	if err := checkUnitToMake(fence, p); err != nil {
		return identity.Object{}, err
	}

	now, err := tx.Now(ctx)
	if err != nil {
		return identity.Object{}, err
	}

	e := p.Entry
	e.At = now

	made, err := writeUnit(ctx, tx, p, e)
	if errors.Is(err, stack.ErrAlreadyExists) || errors.Is(err, workspace.ErrAlreadyExists) {
		// The owner of the name can be a request, a person or a CI.
		return identity.Object{}, fmt.Errorf("%w: the unit name %q is in use", selfservice.ErrUnitName, p.Unit)
	}

	if err != nil {
		return identity.Object{}, err
	}

	e.ObjectID = made.UnitID()

	return made, tx.Append(ctx, []audit.Entry{e})
}

// checkUnitToMake checks the fields of p.
//
// Defense in depth: the service checks the action, the placement and the name,
// and the store checks that p is the unit of its request. This check does not
// rely on them, so that no unit exists without a collection and an audit entry.
func checkUnitToMake(fence namespace.Fence, p *selfservice.Provision) error {
	if p.Request == "" || p.Unit == "" || p.Ref.Name == "" || p.Blueprint.Name == "" || p.Version < 1 {
		return fmt.Errorf("%w: the unit to make needs each field", selfservice.ErrInvalid)
	}

	if p.Collection.Name == "" || p.CollectionID == "" {
		return fmt.Errorf("%w: the unit %q: %w", selfservice.ErrInvalid, p.Unit, collection.ErrNoCollection)
	}

	if p.Ref.Namespace != fence.Namespace || p.Collection.Namespace != fence.Namespace {
		return fmt.Errorf("%w: a unit of %q in the collection of %q", namespace.ErrFenced,
			p.Ref.Namespace, p.Collection.Namespace)
	}

	if err := p.Entry.Validate(); err != nil {
		return fmt.Errorf("entry of the unit %q: %w", p.Unit, err)
	}

	if p.Entry.Namespace != fence.Namespace {
		return fmt.Errorf("%w: the entry of the unit names %q", audit.ErrInvalidEntry, p.Entry.Namespace)
	}

	return nil
}

// checkUnitEntry checks that e says that the unit o was made in the collection
// collectionID, and nothing else. More facts can follow the collection in the
// version, for example the blueprint.
//
// Defense in depth: the service builds the entry from the same unit. This check
// does not rely on it, so that the audit log never names another unit or gives a
// fact of an apply for a create.
func checkUnitEntry(e *audit.Entry, o identity.Object, collectionID string) error {
	if e.Action != string(identity.ActionCollectionCreateUnit) || e.Object != o.String() ||
		e.Outcome != audit.OutcomeSuccess || e.Kind != audit.KindChange {
		return fmt.Errorf("%w: the entry does not say that the unit %s was made", audit.ErrInvalidEntry, o)
	}

	// A second collection in the rest would give a reader two answers.
	rest, placed := strings.CutPrefix(e.Version+";", "from=none;to="+collectionID+";")
	if !placed || strings.Contains(";"+rest, ";from=") || strings.Contains(";"+rest, ";to=") {
		return fmt.Errorf("%w: the entry does not name the collection %s of the unit %s",
			audit.ErrInvalidEntry, collectionID, o)
	}

	if err := selfservice.CheckAppliedEntry([]audit.Entry{*e}, nil); err != nil {
		return fmt.Errorf("entry of the unit %s: %w", o, err)
	}

	return nil
}

// writeUnit writes the rows of the empty unit of p, at the time of its entry e.
func writeUnit(
	ctx context.Context, tx UnitTx, p *selfservice.Provision, e audit.Entry,
) (identity.Object, error) {
	var none identity.Object

	now := e.At

	o, err := identity.UnitObject(p.Tool, p.Ref.Namespace, p.Unit)
	if err != nil {
		return none, fmt.Errorf("%w: %w", selfservice.ErrUnitName, err)
	}

	if entryErr := checkUnitEntry(&e, o, p.CollectionID); entryErr != nil {
		return none, entryErr
	}

	move := collection.Move{
		Unit: collection.UnitRef{Namespace: p.Ref.Namespace, Tool: p.Tool, Name: p.Unit},
		From: "", To: p.Collection, ToID: p.CollectionID, EndsLock: false,
	}

	switch p.Tool {
	case toolPulumi:
		project, name, _ := strings.Cut(p.Unit, "/")

		ref, refErr := stack.ParseRef(p.Ref.Namespace.String(), project, name)
		if refErr != nil {
			return none, fmt.Errorf("%w: %w", selfservice.ErrUnitName, refErr)
		}

		id := ident.NewID("stk-")

		return o.WithUnitID(id), tx.CreateStack(ctx, stack.Stack{
			NamespaceID: "", CreatedAt: now, UpdatedAt: now, Tags: map[string]string{}, Ref: ref,
			ID: stack.ID(id), Version: 0,
		}, move, e)
	case toolOpenTofu:
		name, nameErr := workspace.ParseName(p.Unit)
		if nameErr != nil {
			return none, fmt.Errorf("%w: %w", selfservice.ErrUnitName, nameErr)
		}

		id := ident.NewID("ws-")

		return o.WithUnitID(id), tx.CreateWorkspace(ctx, emptyWorkspace(p.Ref.Namespace, name, id, now), move, e)
	default:
		return none, fmt.Errorf("%w: a request cannot make a unit of the tool %q", selfservice.ErrInvalid, p.Tool)
	}
}

func emptyWorkspace(ns namespace.Name, name workspace.Name, id string, now time.Time) workspace.Workspace {
	var w workspace.Workspace

	w.CreatedAt, w.UpdatedAt, w.LastRelease = now, now, workspace.NoRelease()
	w.ID, w.Ref, w.Revision = workspace.ID(id), workspace.Ref{Namespace: ns, Name: name}, 1

	return w
}
