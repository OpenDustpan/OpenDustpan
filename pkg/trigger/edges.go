package trigger

import (
	"time"

	"opendustpan.org/opendustpan/pkg/graph"
)

// DeclaredEdge returns the dependency of a follows trigger. Disabling the
// trigger keeps the declaration. An invalid trigger or a
// trigger of another kind declares no edge.
func (t Trigger) DeclaredEdge(updated time.Time) (graph.Edge, bool) {
	if t.Kind != KindFollows || t.Validate() != nil {
		var empty graph.Edge
		return empty, false
	}
	return graph.Edge{
		Source:    t.Source,
		Dependent: t.Unit,
		Kind:      string(KindFollows),
		Evidence:  "declared",
		LastSeen:  updated,
		Ambiguous: false,
	}, true
}
