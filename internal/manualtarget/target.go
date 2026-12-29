// Package manualtarget carries the immutable target of a manual trigger
// fire across the existing manager and dispatcher interfaces.
package manualtarget

import (
	"context"

	"opendustpan.org/opendustpan/pkg/graph"
)

type key struct{}

type target struct {
	unit graph.Unit
	kind string
}

// With binds the request to the unit and kind already resolved. Store.Put
// keeps both immutable. The dispatcher checks the current saver and enabled flag.
func With(ctx context.Context, unit graph.Unit, kind string) context.Context {
	return context.WithValue(ctx, key{}, target{unit: unit, kind: kind})
}

// Matches permits a first lookup or a row with the same target.
func Matches(ctx context.Context, unit graph.Unit, kind string) bool {
	want, bound := ctx.Value(key{}).(target)

	return !bound || (unit == want.unit && kind == want.kind)
}
