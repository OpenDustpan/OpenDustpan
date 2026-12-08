package runner

import "errors"

// ErrIsolation reports the start of a unit whose proxy rules the isolation
// kind of the sandbox cannot keep: the unit would run steps that can open a
// connection around the job proxy of the claim. The start fails before any
// step, and the error names the unit.
var ErrIsolation = errors.New("the isolation kind cannot keep the proxy rules of the unit")
