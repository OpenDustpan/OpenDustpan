// Package route is a package for the runner only: no type of the entry point
// names it.
package route

import "opendustpan.org/opendustpan/internal/hidden"

// Result is the answer of Probe.
type Result struct{ Isolated bool }

// Probe returns a result.
func Probe() Result { return Result{Isolated: true} }

// Leak names a type that another module cannot import.
func Leak() hidden.Value { return hidden.Value{} }
