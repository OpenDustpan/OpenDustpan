// Package allowlistswitch carries the value of the switch of the IP
// allowlists (ipAllowlist.enabled) in the context of one request. The step
// that admits a request reads the switch and stores the value with With. The
// IP allowlist gate reads it with From, so that the object checks of the same
// request do not read the switch again.
//
// The package is internal, so that no code outside this module can store a
// value. A depguard rule lets only the admit step and the gate import it.
package allowlistswitch

import (
	"context"
	"time"
)

// maxAge is the longest time that From trusts a value. A context that
// outlives its request, for example one that a background task keeps, reads
// the switch again after this time. A change of the switch applies to a new
// request at once, and to a request that is already running within this time.
const maxAge = 30 * time.Second

// key is the unexported key type of the value, so that no other package can
// read or replace the value through its own key.
type key struct{}

// value is the switch value that With stores, and the time of the read.
type value struct {
	on bool
	at time.Time
}

// With returns a context that carries the value of the switch that the
// caller read without an error just now. Only a successful read may call
// this: an error must never be stored as "off", so that a failed read keeps
// the fail-closed read of the gate.
func With(ctx context.Context, on bool) context.Context {
	return context.WithValue(ctx, key{}, value{on: on, at: time.Now()})
}

// Value is a switch value that From trusts.
type Value struct {
	// On is true when the lists are on.
	On bool
}

// From returns the switch value of ctx and whether it is trusted. It is not
// trusted when ctx holds no value, the value is older than 30 seconds, or its
// time is in the future. Fail closed: the gate then reads the switch itself.
func From(ctx context.Context) (Value, bool) {
	v, found := ctx.Value(key{}).(value)
	if !found {
		return Value{On: false}, false
	}

	age := time.Since(v.at)
	if age < 0 || age > maxAge {
		return Value{On: false}, false
	}

	return Value{On: v.on}, true
}
