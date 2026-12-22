package mfasvc

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/pkg/audit"
)

// factorCounter adds the attempts of a person to the count of wrong factors.
// The sign-in and the enrollment code share the count, so that a person gets
// one limit for all of them.
type factorCounter struct {
	locks FactorLocks
	now   func() time.Time
}

// add counts one attempt of the person before the check of the factor. It
// returns authgate.ErrNameLocked when the factors of the person are locked.
func (c factorCounter) add(ctx context.Context, base audit.Entry, person string) error {
	_, err := c.locks.AddNameFailure(ctx, authgate.NameFailure{
		Events: c.events(base, person), Scope: authgate.ScopeFactor, Name: person, Sub: "",
		Rule: authgate.FactorRule(),
	})

	return err
}
