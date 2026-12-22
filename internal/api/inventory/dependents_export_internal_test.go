package inventory

import (
	"context"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
)

// ProjectDeclarations exposes the response projection to black-box tests.
func ProjectDeclarations(result *graph.WalkResult, count *int64) (dependentsDocument, error) {
	return declarations(result, count)
}

// ResolveDependentsForTest runs the source resolver of the followers route
// over units, so that a test can send a hostile path or row to it alone.
func ResolveDependentsForTest(units coreinventory.Reader, r *http.Request) (identity.Object, error) {
	var h Handler
	h.units = units

	return h.resolveDependents(nil, r)
}

// DeclaredEdgesForTest reads the edges of start through the check of stored
// declarations over reader.
func DeclaredEdgesForTest(ctx context.Context, reader graph.EdgeReader, start graph.Unit) ([]graph.Edge, error) {
	return declaredEdges{
		reader: reader,
		start:  start,
	}.Edges(
		ctx,
		[]graph.Unit{start},
		graph.Downstream,
		time.Time{},
		10,
	)
}

// AuthorizedFactsForTest reads the facts of start through the check of the
// current source over reader.
func AuthorizedFactsForTest(
	ctx context.Context, reader graph.UnitReader, start graph.Unit, name string,
) (map[graph.Unit]graph.Facts, error) {
	return authorizedFacts{reader: reader, start: start, name: name}.Describe(ctx, []graph.Unit{start})
}
