package postgres_test

import (
	"context"

	"opendustpan.org/opendustpan/pkg/principal"
)

// allowReach is the check of a caller that has the reach of every person.
func allowReach(context.Context, principal.GroupReads, []string, []string) error { return nil }
