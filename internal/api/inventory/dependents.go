package inventory

import (
	"context"
	"errors"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/trigger"
)

const dependentsPath = namespacePath + "/units/{unit_id}/dependents"

// DependentSources binds each graph read to the authenticated caller.
type DependentSources func(identity.Principal) graph.Sources

type dependentsDocument struct {
	Since         time.Time       `json:"since"`
	ResourceCount *int64          `json:"resourceCount"`
	Scope         string          `json:"scope"`
	Edges         []dependentEdge `json:"edges"`
	Hidden        int             `json:"hidden"`
	Truncated     bool            `json:"truncated"`
	Complete      bool            `json:"complete"`
}

type dependentEdge struct {
	LastSeen  time.Time `json:"lastSeen"`
	Kind      string    `json:"kind"`
	Evidence  string    `json:"evidence"`
	Tool      string    `json:"tool"`
	Namespace string    `json:"namespace"`
	UnitID    string    `json:"unitID"`
	Name      string    `json:"name"`
	Blocking  bool      `json:"blocking"`
}

var errDependents = errors.New("cannot read declared followers")

func (h *Handler) resolveDependents(_ http.ResponseWriter, r *http.Request) (identity.Object, error) {
	path, id := r.PathValue("namespace"), r.PathValue("unit_id")
	if _, err := namespace.ParseName(path); (path != "-" && err != nil) || !ident.Valid(id, maxUnitIDLength) {
		return identity.Object{}, coreinventory.ErrUnitNotFound
	}
	entry, err := h.units.GetUnit(r.Context(), id)
	if err != nil {
		if errors.Is(err, coreinventory.ErrUnitNotFound) {
			return identity.Object{}, coreinventory.ErrUnitNotFound
		}
		return identity.Object{}, errDependents
	}
	obj, err := unitObject(entry)
	// Defense in depth: the lookup key alone does not prove the stored identity.
	_, nsErr := namespace.ParseName(entry.Namespace.String())
	if nsErr != nil || err != nil || entry.UnitID != id || (path != "-" && entry.Namespace.String() != path) {
		return identity.Object{}, coreinventory.ErrUnitNotFound
	}
	return obj.WithUnitID(id), nil
}

func (h *Handler) getDependents(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()
	start := graph.Unit{Namespace: obj.Namespace(), Tool: obj.Tool(), ID: obj.UnitID()}
	src := h.dependents(p)
	src.Edges = declaredEdges{reader: src.Edges, start: start}
	src.Units = authorizedFacts{reader: src.Units, start: start, name: obj.UnitName()}
	result, err := graph.Dependents(ctx, src, start)
	if errors.Is(err, graph.ErrNotFound) {
		h.refuseSource(w, r, p, obj)
		return
	}
	if err != nil {
		h.writeError(ctx, w, errDependents)
		return
	}
	entry, err := h.units.GetUnit(ctx, start.ID)
	if err != nil && !errors.Is(err, coreinventory.ErrUnitNotFound) {
		h.writeError(ctx, w, errDependents)
		return
	}
	// Defense in depth: the projection can change after the graph read.
	if err != nil || entry.UnitID != start.ID || entry.Tool != start.Tool || entry.Namespace != start.Namespace ||
		entry.Name != obj.UnitName() {
		h.refuseSource(w, r, p, obj)
		return
	}
	doc, err := declarations(&result, entry.ResourceCount)
	if err != nil {
		h.writeError(ctx, w, err)
		return
	}
	h.writeJSON(ctx, w, http.StatusOK, doc)
}

func (h *Handler) refuseSource(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()
	h.guard.Record(
		ctx,
		r,
		p,
		refusal.Denial{
			Action:       identity.ActionUnitRead,
			Object:       obj,
			Reason:       "cannot read the current source",
			ReasonWithin: nil,
			Window:       0,
		},
	)
	h.writeError(ctx, w, coreinventory.ErrUnitNotFound)
}

type authorizedFacts struct {
	reader graph.UnitReader
	start  graph.Unit
	name   string
}

func (a authorizedFacts) Describe(ctx context.Context, units []graph.Unit) (map[graph.Unit]graph.Facts, error) {
	facts, err := a.reader.Describe(ctx, units)
	if err != nil {
		return nil, errDependents
	}
	// Defense in depth: the graph checks stable IDs. A rename or delete
	// since authorization must also stop the walk before it reads edges.
	if f, ok := facts[a.start]; ok && (f.Name != a.name || f.Deleted) {
		return nil, graph.ErrNotFound
	}
	return facts, nil
}

func declarations(result *graph.WalkResult, count *int64) (dependentsDocument, error) {
	doc := dependentsDocument{
		Scope:         "declaredFollowers",
		Complete:      false,
		Since:         result.Complete.Since,
		Hidden:        result.Complete.Hidden,
		Truncated:     result.Complete.Truncated,
		ResourceCount: count,
		Edges:         make([]dependentEdge, 0, len(result.Edges)),
	}
	names := make(map[graph.Unit]string, len(result.Nodes))
	for i := range result.Nodes {
		node := &result.Nodes[i]
		names[node.Unit] = node.Facts.Name
	}
	for i := range result.Edges {
		edge := &result.Edges[i]
		u := edge.Dependent
		name, ok := names[u]
		if !ok {
			return dependentsDocument{}, errDependents
		}
		doc.Edges = append(
			doc.Edges,
			dependentEdge{
				Kind:      edge.Kind,
				Evidence:  edge.Evidence,
				LastSeen:  edge.LastSeen,
				Blocking:  edge.Source.Tool == stack.InventoryTool,
				Tool:      toolLabel(u.Tool),
				Namespace: u.Namespace.String(),
				UnitID:    u.ID,
				Name:      name,
			},
		)
	}
	return doc, nil
}

type declaredEdges struct {
	reader graph.EdgeReader
	start  graph.Unit
}

func (d declaredEdges) Edges(
	ctx context.Context,
	units []graph.Unit,
	dir graph.Direction,
	since time.Time,
	limit int,
) ([]graph.Edge, error) {
	edges, err := d.reader.Edges(ctx, units, dir, since, limit)
	if err != nil {
		return nil, errDependents
	}
	// Defense in depth: check stored declarations before the graph looks
	// up followers. The trigger checks these constraints on write too.
	for i := range edges {
		if !validDeclaration(&edges[i], d.start) {
			return nil, errDependents
		}
	}
	return edges, nil
}

// validDeclaration reports whether edge is a declared follow of start by a
// unit of the same namespace.
func validDeclaration(edge *graph.Edge, start graph.Unit) bool {
	dep := edge.Dependent

	return edge.Source == start && dep.Namespace == start.Namespace && dep != start &&
		dep.Validate() == nil &&
		// The unit check accepts each tool name. Only the tools of the
		// inventory can follow a source.
		(dep.Tool == toolCodePulumi || dep.Tool == toolCodeOpenTofu) &&
		edge.Kind == string(trigger.KindFollows) &&
		edge.Evidence == "declared" &&
		!edge.Ambiguous &&
		!edge.LastSeen.IsZero()
}
