package sqlite

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
)

// TestSchemaOfRefusesAnUnknownSide proves that a side outside SideBefore and
// SideAfter gets no schema and ErrBreakGlassUnavailable, so a read never
// guesses the data of a swap.
func TestSchemaOfRefusesAnUnknownSide(t *testing.T) {
	t.Parallel()

	for _, side := range []principal.Side{0, principal.SideAfter + 1, -1} {
		schema, err := schemaOf(side)
		if !errors.Is(err, principal.ErrBreakGlassUnavailable) || schema != "" {
			t.Fatalf("schemaOf(%d) = %q, %v; want no schema and ErrBreakGlassUnavailable", side, schema, err)
		}
	}

	for side, want := range map[principal.Side]breakGlassSchema{
		principal.SideBefore: breakGlassSchemaLive,
		principal.SideAfter:  breakGlassSchemaMain,
	} {
		if got, err := schemaOf(side); err != nil || got != want {
			t.Fatalf("schemaOf(%d) = %q, %v; want %q", side, got, err, want)
		}
	}
}
