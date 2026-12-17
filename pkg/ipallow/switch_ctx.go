package ipallow

import (
	"context"
	"time"
)

// switchMaxAge is the longest time that a gate trusts a switch value in a
// context. A context that outlives its request, for example one that a
// background task keeps, reads the switch again after this time. A change of
// the switch applies to a new request at once, and to a request that is
// already running within this time.
const switchMaxAge = 30 * time.Second

type switchKey struct{}

// switchValue is the switch value that WithSwitch stores.
type switchValue struct {
	on bool
	at time.Time
}

// WithSwitch returns a context that carries the value of the switch of the
// lists that the caller read without an error at the time at. The gate uses the
// value for up to 30 seconds and does not read the switch again. Only a
// successful read may call this: an error must never be stored as "off", so
// that a failed read keeps the fail-closed read of the gate.
func WithSwitch(ctx context.Context, on bool, at time.Time) context.Context {
	return context.WithValue(ctx, switchKey{}, switchValue{on: on, at: at})
}

// switchFrom returns the switch value of ctx. It answers false when ctx holds
// no value, the value is older than switchMaxAge, or its time is in the
// future. Fail closed: the gate then reads the switch itself.
func switchFrom(ctx context.Context) (switchValue, bool) {
	v, found := ctx.Value(switchKey{}).(switchValue)
	if !found {
		return switchValue{on: false, at: time.Time{}}, false
	}

	age := time.Since(v.at)
	if age < 0 || age > switchMaxAge {
		return switchValue{on: false, at: time.Time{}}, false
	}

	return v, true
}
