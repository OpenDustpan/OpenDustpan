package triggers

import (
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// limitSave is the save that checkLimits checks: in, and the saved trigger
// old that a replace changes, or nil for a create.
type limitSave struct {
	in  *trigger.SaveInput
	old *trigger.Trigger
}

// checkLimits refuses a save of in on the unit of t that would exceed a
// trigger limit, before the manager is called. old is the saved trigger that a
// replace changes, and nil for a create. It returns a *trigger.LimitError for
// a save above a limit, and an error for a failed read: a failed read refuses
// the save.
//
// Defense in depth: the manager checks the limits again before the write, and
// the store checks them in its fenced write transaction. This check stays so
// that the HTTP adapter does not rely on either of them. It is a pre-check:
// two saves at the same time can both pass it, and the check of the store
// decides.
func (h *Handler) checkLimits(r *http.Request, p identity.Principal, t *target, c limitSave) error {
	in, old := c.in, c.old
	// Defense in depth: the manager repeats this check. A refused binding must
	// not probe a source or the limits of a unit through this preflight.
	if in.RunAsID != "" && h.manager.CheckBinding(r.Context(), p, in) != nil {
		return trigger.ErrRunAs
	}
	if old != nil && old.RunAsID != "" && in.RunAsID == "" {
		return trigger.ErrRunAs
	}
	save := trigger.Trigger{
		ID: "", Unit: graph.Unit{Namespace: t.ns.Name, Tool: t.unit.Tool, ID: t.unit.UnitID}, Kind: in.Kind,
		Frequency: in.Frequency, Source: graph.Unit{Namespace: "", Tool: "", ID: ""}, Enabled: in.Enabled,
		LastSaver: "", RunAsID: "", Paths: trigger.StoredPaths(""), LastSaverID: "",
	}

	if old != nil {
		save.ID = old.ID
	}

	if in.Kind == trigger.KindFollows && in.SourceID != "" {
		source, err := h.limitSource(r, p, t, in.SourceID)
		if err != nil {
			return err
		}

		save.Source = source
	}

	usage, err := h.limits.LimitUsage(r.Context(), save.Unit, trigger.LimitSource(&save))
	if err != nil {
		return fmt.Errorf("read trigger limits: %w", err)
	}

	return trigger.CheckLimits(usage, &save, old)
}

// limitSource returns the live source unit sourceID of a follows trigger for
// the count of its followers. The count of a source tells how many units
// follow it, so the caller must hold unit:read on it. A source that the caller
// cannot read, an unknown source and a source of another namespace are refused
// with the same answer as the manager gives, before any count.
func (h *Handler) limitSource(
	r *http.Request, p identity.Principal, t *target, sourceID string,
) (graph.Unit, error) {
	ctx := r.Context()
	noSource := graph.Unit{Namespace: "", Tool: "", ID: ""}
	gone := &trigger.DeniedError{
		Action: trigger.SettingsAction, Object: identity.NamespaceObject(t.ns.Name), Cause: nil,
	}

	if !ident.Valid(sourceID, maxUnitIDLength) {
		return noSource, gone
	}

	e, err := h.units.GetUnit(ctx, sourceID)
	if errors.Is(err, coreinventory.ErrUnitNotFound) {
		return noSource, gone
	}

	if err != nil {
		return noSource, fmt.Errorf("get source unit: %w", err)
	}

	// Defense in depth: the inventory looks a unit up by its ID alone. A unit
	// of another namespace is no source here, whatever the manager decides.
	if e.Namespace != t.ns.Name || e.UnitID != sourceID {
		return noSource, gone
	}

	source := graph.Unit{Namespace: t.ns.Name, Tool: e.Tool, ID: e.UnitID}

	obj, err := identity.UnitObject(e.Tool, t.ns.Name, e.Name)
	if err != nil {
		return noSource, gone
	}

	ok, err := h.manager.CanRead(ctx, p, source)
	if err != nil {
		return noSource, fmt.Errorf("check the read of the source: %w", err)
	}

	if !ok {
		return noSource, &trigger.DeniedError{
			Action: identity.ActionUnitRead, Object: obj.WithUnitID(e.UnitID), Cause: nil,
		}
	}

	return source, nil
}

// refuseOverLimit runs checkLimits for c and answers its refusal. It returns false
// when the request is answered. A limit refusal writes the same audit entry as
// a refusal of the store, and a refused source writes the entry of the
// manager, so one refusal writes one entry.
func (h *Handler) refuseOverLimit(
	w http.ResponseWriter, r *http.Request, p identity.Principal, t *target, c limitSave,
) bool {
	err := h.checkLimits(r, p, t, c)
	if err == nil {
		return true
	}

	h.manageError(r, p, err)
	h.recordSaveRefusal(r, p, t.obj, err)
	h.writeError(r.Context(), w, err)

	return false
}
