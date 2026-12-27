package triggers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/logtext"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// maxUnitIDLength bounds the unit ID of a path. A longer value is no unit ID.
const maxUnitIDLength = 100

// target is the object of a request, found before any authorization check: the
// namespace, the live unit of the path and its authorization object, and the
// trigger when the route resolves it before authorization.
type target struct {
	ns      namespace.Namespace
	unit    coreinventory.Entry
	obj     identity.Object
	trigger trigger.Trigger
	// settings is the settings record of the unit, or nil for a unit with no
	// record. It is known only when settingsRead is true (Handler.unitSettings).
	settings     *unitsettings.Settings
	settingsRead bool
}

// findNamespace returns the namespace that the path names. A name that is not
// valid and a namespace that does not exist answer errNotFound alike.
func (h *Handler) findNamespace(r *http.Request) (namespace.Namespace, error) {
	name, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return namespace.Namespace{}, errNotFound
	}

	ns, err := h.namespaces.Get(r.Context(), name)
	// Defense in depth: writeError maps the raw namespace.ErrNotFound to the
	// same 404. This mapping stays so that this resolver does not rely on that
	// error-writer mapping.
	if errors.Is(err, namespace.ErrNotFound) {
		return namespace.Namespace{}, errNotFound
	}

	if err != nil {
		return namespace.Namespace{}, fmt.Errorf("get namespace: %w", err)
	}

	return ns, nil
}

// resolveUnit finds the live unit with the unit ID of the path in the namespace
// of the path. The unit ID is unique in the installation, so the path holds no
// tool. A unit of another namespace, an unknown unit and a deleted unit answer
// errNotFound alike.
func (h *Handler) resolveUnit(r *http.Request) (target, error) {
	ns, err := h.findNamespace(r)
	if err != nil {
		return target{}, err
	}

	unitID := r.PathValue("unit_id")
	if !ident.Valid(unitID, maxUnitIDLength) {
		return target{}, errNotFound
	}

	e, err := h.units.GetUnit(r.Context(), unitID)
	if errors.Is(err, coreinventory.ErrUnitNotFound) {
		return target{}, errNotFound
	}

	if err != nil {
		return target{}, fmt.Errorf("get unit: %w", err)
	}

	// Defense in depth: the inventory looks a unit up by its ID alone. A unit
	// of another namespace must not answer under this namespace, whatever the
	// caller may read there.
	if e.Namespace != ns.Name || e.UnitID != unitID {
		return target{}, errNotFound
	}

	obj, err := identity.UnitObject(e.Tool, ns.Name, e.Name)
	if err != nil {
		h.logger.WarnContext(r.Context(), "stored unit has no valid object",
			slog.String("unit_id", logtext.Clean(unitID)), slog.String("error", logtext.Clean(err.Error())))

		return target{}, errNotFound
	}

	return target{
		ns:           ns,
		unit:         e,
		obj:          obj.WithUnitID(e.UnitID),
		trigger:      noTrigger(),
		settings:     nil,
		settingsRead: false,
	}, nil
}

// resolveTrigger finds the unit of the path and the trigger of the path on it.
// An invalid ID, an unknown trigger and a trigger of another unit answer
// errNotFound alike.
func (h *Handler) resolveTrigger(r *http.Request) (target, error) {
	return h.resolveWith(r, h.store.Get)
}

// resolveStoredTrigger is resolveTrigger for a delete. It reads the row as the
// store holds it, so that a row that fails its checks can still be removed: a
// stored kind, frequency, source, enabled flag, last saver or last saver ID
// that is not valid does not stop a delete. The row must still name the live
// unit of the path: this route answers not-found for a trigger whose unit
// namespace or unit ID does not match the path, or whose ID is not valid, so
// such a row is not reachable through it. Every other route reads with Get,
// which refuses a row that fails its checks.
func (h *Handler) resolveStoredTrigger(r *http.Request) (target, error) {
	return h.resolveWith(r, h.store.Stored)
}

// resolveWith finds the trigger of the path with read.
func (h *Handler) resolveWith(
	r *http.Request, read func(context.Context, namespace.Name, trigger.ID) (trigger.Trigger, error),
) (target, error) {
	t, err := h.resolveUnit(r)
	if err != nil {
		return target{}, err
	}

	if readErr := h.readTrigger(r, &t, read); readErr != nil {
		return target{}, readErr
	}

	return t, nil
}

// readTrigger resolves a trigger on a unit that the route already found.
func (h *Handler) readTrigger(
	r *http.Request, t *target, read func(context.Context, namespace.Name, trigger.ID) (trigger.Trigger, error),
) error {
	id := trigger.ID(r.PathValue("trigger_id"))
	if id.Validate() != nil {
		return errNotFound
	}

	got, err := read(r.Context(), t.ns.Name, id)
	// Defense in depth: writeError maps the raw trigger.ErrNotFound to the
	// same 404. This mapping stays so that this resolver does not rely on that
	// error-writer mapping.
	if errors.Is(err, trigger.ErrNotFound) {
		return errNotFound
	}

	// A stored row that fails its checks (the store wraps trigger.ErrInvalid)
	// answers as an unknown trigger, even for an authorized caller. Another
	// answer would tell a caller with no right on the unit that a damaged row
	// exists. The cause goes to the log.
	if err != nil && errors.Is(err, trigger.ErrInvalid) {
		h.logger.WarnContext(r.Context(), "stored trigger is not served",
			slog.String("trigger_id", logtext.Clean(string(id))), slog.String("error", logtext.Clean(err.Error())))

		return errNotFound
	}

	if err != nil {
		return fmt.Errorf("get trigger: %w", err)
	}

	// Defense in depth: the store looks a trigger up by its namespace and ID.
	// A trigger of another unit must not answer under this unit.
	if got.Unit.Namespace != t.ns.Name || got.Unit.ID != t.unit.UnitID {
		return errNotFound
	}

	t.trigger = got

	return nil
}

// noTrigger is the trigger of a target that has none.
func noTrigger() trigger.Trigger {
	return trigger.Trigger{
		ID: "", Unit: graph.Unit{Namespace: "", Tool: "", ID: ""}, Kind: "",
		Frequency: trigger.Frequency{Preset: "", Cron: ""}, Source: graph.Unit{Namespace: "", Tool: "", ID: ""},
		Enabled: false, LastSaver: "", RunAsID: "", Paths: trigger.StoredPaths(""), LastSaverID: "",
	}
}
