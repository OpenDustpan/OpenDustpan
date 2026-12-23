// Package holdername decides who sees the name of the principal that holds a lock or
// made a state version. A person sees the name. A job token gets the job in its
// place, because a step of a plan runs code before a person approved a change,
// and that code must not learn the login of a person.
//
// The answer hides the name until the request says otherwise: a route that never
// calls WithCaller shows no name. So a forgotten call hides a name from a
// person, and never shows one to a job.
package holdername

import (
	"context"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
)

// Other is the name of a principal that the caller may not see, when no job is
// known in its place.
const Other = "another-principal"

// shownKey is the context key of the mark that WithCaller sets.
type shownKey struct{}

// WithCaller returns ctx for a request of p. The names of principals are visible
// in it, unless p has any mark of a job token.
func WithCaller(ctx context.Context, p identity.Principal) context.Context {
	return context.WithValue(ctx, shownKey{}, !p.ClaimsJob())
}

// Shown reports whether the caller of ctx may see the name of a principal.
func Shown(ctx context.Context) bool {
	shown, ok := ctx.Value(shownKey{}).(bool)

	return ok && shown
}

// Name returns subject when the caller of ctx may see it. Any other caller gets
// job, the job that acted for the subject, or Other when there is none. An empty
// subject stays empty, because it says that nobody holds the object.
func Name(ctx context.Context, subject, job string) string {
	switch {
	case subject == "" || Shown(ctx):
		return subject
	case job != "":
		return job
	default:
		return Other
	}
}

// Manual returns the refusal of a manual lock with the name of its holder as the
// caller of ctx may see it. It does not change e. It returns nil for nil.
func Manual(ctx context.Context, e *manuallock.LockedError) *manuallock.LockedError {
	if e == nil {
		return nil
	}

	out := *e
	out.Lock.Holder = Name(ctx, e.Lock.Holder, "")

	return &out
}
