package inventory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/logtext"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
)

// maxUnitIDLength bounds the unit ID of a path. A longer value is no unit ID.
const maxUnitIDLength = 100

// resolveUnitByID returns the unit reference of the live unit whose stable
// ID is in the path. An unknown ID and a deleted unit give the error that
// answers 404, the same answer as a denied caller gets.
func (h *Handler) resolveUnitByID(_ http.ResponseWriter, r *http.Request) (identity.Object, error) {
	return h.liveUnitByID(r.Context(), r.PathValue("unitID"))
}

func (h *Handler) liveUnitByID(ctx context.Context, unitID string) (identity.Object, error) {
	// Defense in depth: the store may check the ID too; this boundary check
	// stays so that a raw path value never reaches the store.
	if !ident.Valid(unitID, maxUnitIDLength) {
		return identity.Object{}, coreinventory.ErrUnitNotFound
	}

	e, err := h.units.GetUnit(ctx, unitID)
	if err != nil {
		if errors.Is(err, coreinventory.ErrUnitNotFound) {
			return identity.Object{}, coreinventory.ErrUnitNotFound
		}

		return identity.Object{}, fmt.Errorf("inventory unit: %w", err)
	}

	// Defense in depth: the store looks a unit up by its ID. A row with
	// another unit ID must not answer for this path, whatever the store
	// returned. The path check and the authorization check do not replace it.
	if e.UnitID != unitID {
		return identity.Object{}, coreinventory.ErrUnitNotFound
	}

	obj, err := unitObject(e)
	if err != nil {
		// A stored row with a tool or a name that is not valid answers as an
		// unknown unit, before any authorization check, so that the answer
		// does not tell a caller that the damaged row exists and does not
		// repeat the stored text. The cause goes to the log.
		h.logger.WarnContext(ctx, "stored unit has no valid object",
			slog.String("unit_id", logtext.Clean(e.UnitID)), slog.String("error", logtext.Clean(err.Error())))

		return identity.Object{}, coreinventory.ErrUnitNotFound
	}

	return obj, nil
}

// getUnit answers GET /api/dustpan/v1/namespaces/-/units/{unitID} with the unit entry that
// the unit list gives for the same unit. The route wrapper already allowed
// unit:read on the unit and namespace:read on its namespace.
//
// The read can see a rename between the resolver and the handler. The handler
// answers 404 then, because the wrapper authorized the old name.
func (h *Handler) getUnit(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	unitID := r.PathValue("unitID")

	e, err := h.units.GetUnit(ctx, unitID)
	if err != nil {
		if errors.Is(err, coreinventory.ErrUnitNotFound) {
			h.writeError(ctx, w, coreinventory.ErrUnitNotFound)

			return
		}

		h.writeError(ctx, w, fmt.Errorf("inventory unit: %w", err))

		return
	}

	// Defense in depth: a row that changed or was replaced after the resolver
	// read must not answer. The authorized object holds the name, tool and
	// namespace but no stable ID, so the ID is checked here again. This check
	// does not rely on the resolver check, the store lookup by ID or the
	// authorization of the route wrapper.
	if got, err := unitObject(e); e.UnitID != unitID || err != nil || got.String() != obj.String() {
		h.writeError(ctx, w, coreinventory.ErrUnitNotFound)

		return
	}

	units := []unitEntry{h.toUnitEntry(e)}
	if err := h.addOpenHolds(ctx, e.Namespace.String(), units); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, units[0])
}

// unitOpening names the reason and time of one open hold. Unit read access
// does not grant access to the job that caused the hold.
type unitOpening struct {
	OpenedAt time.Time `json:"openedAt"`
	Reason   string    `json:"reason"`
}

// addOpenHolds reads the holds only after the authorization and pagination
// checks. Historical entries never get the holds of the current unit.
func (h *Handler) addOpenHolds(ctx context.Context, ns string, units []unitEntry) error {
	reader, ok := h.units.(changehold.UnitReader)
	if !ok || len(units) == 0 {
		return nil
	}

	ids := make([]string, len(units))
	byID := make(map[string]*unitEntry, len(units))
	for i := range units {
		ids[i] = units[i].UnitID
		byID[ids[i]] = &units[i]
	}

	holds, err := reader.OpenUnitHolds(ctx, ns, ids)
	if err != nil {
		return fmt.Errorf("read open holds: %w", err)
	}

	for i := range holds {
		hold := &holds[i]
		unit := byID[hold.UnitID]
		// Defense in depth: a rename between reads or a wrong row from
		// the store must not attach a hold to a different authorized object.
		if unit == nil || unit.Namespace != ns || unit.Reference != hold.Reference ||
			!hold.Reason.Valid() || hold.OpenedAt.IsZero() {
			return changehold.ErrInvalid
		}
		unit.ChangeHolds = append(unit.ChangeHolds, unitOpening{
			OpenedAt: hold.OpenedAt.UTC(), Reason: string(hold.Reason),
		})
		if opensNotStoredState(hold.Reason) {
			addNotStoredState(unit, hold.OpenedAt.UTC())
		}
	}

	return nil
}

// notStoredUnits reads the open holds of the units in batch and reports the
// units with a final-state-missing or final-state-refused hold. It repeats the
// check that the store query uses so that the HTTP filter stays a defense in
// depth against a store that returns unselected units.
func (h *Handler) notStoredUnits(
	ctx context.Context, batch []coreinventory.Entry,
) (map[string]bool, error) {
	out := make(map[string]bool, len(batch))
	reader, ok := h.units.(changehold.UnitReader)
	if !ok || len(batch) == 0 {
		return out, nil
	}
	ids, units, err := batchHoldTargets(batch)
	if err != nil {
		return nil, err
	}
	holds, err := reader.OpenUnitHolds(ctx, batch[0].Namespace.String(), ids)
	if err != nil {
		return nil, fmt.Errorf("read open holds: %w", err)
	}
	for i := range holds {
		hold := &holds[i]
		unit := units[hold.UnitID]
		// Defense in depth: the store keeps holds of the units of this page
		// only; a wrong unit or row must not select a unit.
		if unit == nil || hold.Reference != unit.Reference() || !hold.Reason.Valid() || hold.OpenedAt.IsZero() {
			return nil, changehold.ErrInvalid
		}
		if opensNotStoredState(hold.Reason) {
			out[hold.UnitID] = true
		}
	}

	return out, nil
}

// batchHoldTargets checks that the store page names one namespace and has
// unique IDs, and returns the IDs and units of the page.
func batchHoldTargets(
	batch []coreinventory.Entry,
) ([]string, map[string]*coreinventory.Entry, error) {
	ns := batch[0].Namespace
	ids := make([]string, 0, len(batch))
	units := make(map[string]*coreinventory.Entry, len(batch))
	for i := range batch {
		unit := &batch[i]
		if unit.Namespace != ns {
			return nil, nil, fmt.Errorf("%w: a store page mixes namespaces", errUnitOrder)
		}
		if _, dup := units[unit.UnitID]; dup {
			return nil, nil, fmt.Errorf("%w: duplicate unit %q in a store page", errUnitOrder, unit.UnitID)
		}
		units[unit.UnitID] = unit
		ids = append(ids, unit.UnitID)
	}

	return ids, units, nil
}

// opensNotStoredState reports whether the hold reason records a final state
// that is missing or refused.
func opensNotStoredState(reason changehold.OpenCode) bool {
	return reason == changehold.OpenFinalStateMissing || reason == changehold.OpenFinalStateRefused
}

// addNotStoredState adds the state-not-stored badge at its place in the badge
// order, once per unit. The state is separate from the tool lock.
func addNotStoredState(unit *unitEntry, since time.Time) {
	for i := range unit.States {
		if unit.States[i].State == string(coreinventory.StateNotStored) {
			return
		}
	}
	entry := stateEntry{State: string(coreinventory.StateNotStored), Since: formatTime(since)}
	at := len(unit.States)
	for i, s := range unit.States {
		if stateOrder(s.State) > stateOrder(entry.State) {
			at = i

			break
		}
	}
	unit.States = append(unit.States, stateEntry{State: "", Since: ""})
	copy(unit.States[at+1:], unit.States[at:])
	unit.States[at] = entry
}

// stateOrder returns the badge position of the wire value state.
func stateOrder(state string) int {
	for i, s := range coreinventory.States() {
		if string(s) == state {
			return i
		}
	}

	return len(coreinventory.States())
}
