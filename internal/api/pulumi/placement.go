package pulumi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// PlacementRules finds the placement rule of a new stack.
type PlacementRules interface {
	// Place returns the first placement rule of ns that matches the new stack.
	// It returns an error that matches collection.ErrNoPlacement when no rule
	// matches. It writes nothing.
	Place(ctx context.Context, ns namespace.Name, tool, project, stackName string) (collection.Rule, error)
}

// PlacementCollections reads a collection of a placement rule.
type PlacementCollections interface {
	// CollectionID returns the stable ID of the collection obj, and false when
	// the collection does not exist. A missing collection is not an error: the
	// caller answers with collection.ErrPlacementCollectionMissing.
	CollectionID(ctx context.Context, obj identity.Object) (string, bool, error)
}

// Placer chooses the collection of a new stack. The stack store then makes the
// stack and its membership in one transaction. The server gives the Placer the
// placement rules and the collections of the installation. Without a Placer
// the server makes no stack.
type Placer struct {
	Rules       PlacementRules
	Collections PlacementCollections
}

// placement is the collection that a new stack goes into: the rule that chose
// it and the stable ID of the collection that the caller was authorized on.
type placement struct {
	rule collection.Rule
	id   string
}

// choosePlacement finds the collection of the new stack ref and authorizes the
// caller on it. It writes the answer and returns false when the stack must not
// be made: no rule matches, the caller lacks collection:create-unit on the
// collection of the rule, or the collection does not exist. A missing
// collection answers with an error that matches
// collection.ErrPlacementCollectionMissing. Without a Placer the stack gets no
// collection and the answer is true.
//
// Defense in depth: the route already authorizes unit:manage on the new unit.
// The check of collection:create-unit stays here, in front of the write, so
// that no other check can stand in for it.
func (h *Handler) choosePlacement(
	w http.ResponseWriter, r *http.Request, p identity.Principal, ref stack.Ref,
) (placement, bool) {
	ctx := r.Context()

	var none placement

	if h.placer == nil {
		// A namespace that does not exist gets its own error first, as it does
		// when a rule is missing.
		if _, nsErr := h.namespaces.WritableHere(ctx, ref.Namespace); nsErr != nil {
			h.writeNamespaceNotFound(ctx, w, p, ref.Namespace, fmt.Errorf("create stack %s: %w", ref, nsErr))

			return none, false
		}

		h.recordPlacementRefusal(r, p, ref, "placement is not configured")
		h.writeError(ctx, w, errPlacementOff)

		return none, false
	}

	rule, err := h.placer.Rules.Place(ctx, ref.Namespace, unitTool, ref.Project.String(), ref.Stack.String())
	if errors.Is(err, collection.ErrNoPlacement) {
		// A namespace that does not exist has no rules. Its error comes first,
		// so that the CLI gets the hint to set the default organization and
		// not the error of a missing rule.
		if _, nsErr := h.namespaces.WritableHere(ctx, ref.Namespace); nsErr != nil {
			h.writeNamespaceNotFound(ctx, w, p, ref.Namespace, fmt.Errorf("create stack %s: %w", ref, nsErr))

			return none, false
		}

		// A stack that exists is a conflict, whatever the rules say.
		if _, getErr := h.stacks.Get(ctx, ref); getErr == nil {
			h.writeError(ctx, w, fmt.Errorf("create stack %s: %w", ref, stack.ErrAlreadyExists))

			return none, false
		}
	}

	if err != nil {
		h.recordPlacementRefusal(r, p, ref, "stack placement failed")
		h.writeError(ctx, w, err)

		return none, false
	}

	target := identity.CollectionObject(ref.Namespace, rule.CollectionName.String())

	err = h.guard.Authorize(ctx, r, p, identity.ActionCollectionCreateUnit, target)
	if err != nil {
		h.writeError(ctx, w, fmt.Errorf("authorize %s: %w", identity.ActionCollectionCreateUnit, err))

		return none, false
	}

	id, err := h.readPlacementCollection(ctx, target, &rule)
	if err != nil {
		h.recordPlacementRefusal(r, p, ref, "stack placement failed")
		h.writeError(ctx, w, err)

		return none, false
	}

	return placement{rule: rule, id: id}, true
}

func (h *Handler) readPlacementCollection(
	ctx context.Context, target identity.Object, rule *collection.Rule,
) (string, error) {
	id, found, err := h.placer.Collections.CollectionID(ctx, target)
	if err != nil {
		return "", fmt.Errorf("read placement collection: %w", err)
	}
	// Defense in depth: the service selects an ID, and the store checks it
	// on the write. A name read here must still return that same ID.
	if !found || id != rule.CollectionID || collection.ValidateCollectionID(rule.CollectionID) != nil {
		return "", fmt.Errorf("placement rule %s names collection %q (%s): %w",
			rule.ID, rule.CollectionName, rule.CollectionID, collection.ErrPlacementCollectionMissing)
	}
	return id, nil
}

// recordPlacementRefusal writes the entry of a create that the placement
// refused. The entry names the unit, so a user can ask why the stack is
// missing.
func (h *Handler) recordPlacementRefusal(r *http.Request, p identity.Principal, ref stack.Ref, reason string) {
	obj, err := unitObject(ref)
	if err != nil {
		// The route parsed the reference before the placement ran, so this is
		// unreachable in practice. It falls back to the namespace, so the
		// entry still carries the namespace of the refusal.
		obj = identity.NamespaceObject(ref.Namespace)
	}

	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action: identity.ActionCollectionCreateUnit, Object: obj,
		Reason: reason, ReasonWithin: nil, Window: 0,
	})
}

// errPlacementOff reports a server with no Placer: it keeps no placement
// rules, so it cannot put a new stack in a collection and makes no stack.
var errPlacementOff = errors.New(
	"this server keeps no placement rules, so it cannot place a new stack: use a store with collections and placement rules",
)

// stackPlacement returns the placement that puts the new stack ref in the
// collection of at, with the audit entry that names the rule and the caller.
func stackPlacement(r *http.Request, p identity.Principal, ref stack.Ref, at placement) (stack.Placement, error) {
	obj, err := unitObject(ref)
	if err != nil {
		return stack.Placement{}, err
	}

	entry := changeEntry(changeAudit{
		request: r, principal: p, object: obj, action: identity.ActionCollectionCreateUnit,
	})
	entry.Version = "from=none;to=" + at.rule.CollectionID + ";rule=" + at.rule.ID

	return stack.Placement{
		Collection:   collection.Ref{Namespace: ref.Namespace, Name: at.rule.CollectionName},
		CollectionID: at.id,
		Entry:        entry,
	}, nil
}

// writeStateError writes the answer for an error of a state write. A write to
// a stack in no collection also writes an entry of the refusal to the audit
// log, with the principal that asked: the entry says that the stack is in no
// collection, so a user can ask why the write failed.
//
// The update service and the stores make this refusal. The adapter does not
// read the collection of the stack again, so the write path pays no extra
// read. It only maps the refusal and records it.
func (h *Handler) writeStateError(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, err error,
) {
	if errors.Is(err, collection.ErrNoCollection) {
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: identity.ActionUnitWrite, Object: obj,
			Reason: "stack in no collection", ReasonWithin: nil, Window: 0,
		})
	}

	// The guard of the route refuses such a job first. This entry records a
	// refusal of the stack service when the guard did not run.
	if errors.Is(err, stack.ErrJobWrite) {
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: identity.ActionUnitWrite, Object: obj,
			Reason: "the job may not write the stack", ReasonWithin: nil, Window: 0,
		})
	}

	// Defense in depth: the start handler stores only a version that passes
	// stack.ValidCLIVersion, so this refusal is not expected. It is audited
	// so that a new caller that skips that check still leaves a record.
	if errors.Is(err, stack.ErrInvalidCLIVersion) {
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: identity.ActionUnitWrite, Object: obj,
			Reason: "invalid CLI version", ReasonWithin: nil, Window: 0,
		})
	}

	if errors.Is(err, stack.ErrUpdateExpired) {
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: identity.ActionUnitWrite, Object: obj,
			Reason: "update " + expiredReason, ReasonWithin: nil, Window: 0,
		})
	}

	// The claim of the job ended after the authentication of the request. The
	// store refuses the start in its transaction.
	if errors.Is(err, stack.ErrJobNotLive) {
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: identity.ActionUnitWrite, Object: obj,
			Reason: "the job has no live claim on the stack", ReasonWithin: nil, Window: 0,
		})
	}

	// The gates let the write pass, and then another update saved a state. The
	// decision record says that the write may go on, so this entry says that it
	// did not.
	if errors.Is(err, stack.ErrStateChanged) {
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: identity.ActionUnitWrite, Object: obj,
			Reason: "the state changed after the gates read it", ReasonWithin: nil, Window: 0,
		})
	}

	h.writeError(r.Context(), w, err)
}
