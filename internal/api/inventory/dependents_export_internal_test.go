package inventory

import "opendustpan.org/opendustpan/pkg/graph"

// ProjectDeclarations exposes the response projection to black-box tests.
func ProjectDeclarations(result *graph.WalkResult, count *int64) (dependentsDocument, error) {
	return declarations(result, count)
}
