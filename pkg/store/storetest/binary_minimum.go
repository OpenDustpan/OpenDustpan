package storetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/schema"
)

// RunBinaryMinimum executes the conformance suite of
// installation.MinimumChecker, which installation.InstanceStore holds,
// against stores from h. Before the minimum goes up, each binary passes. After
// it goes up, a binary below the minimum gets a *schema.MinimumError that
// names both versions, and a binary at the minimum and a dev build pass. A
// successor binary on the same database passes.
func RunBinaryMinimum(t *testing.T, h ControlMinimumHarness) {
	t.Helper()

	binaries := []controlBinary{
		{name: "below the minimum", version: "v0.4.9", below: true},
		{name: "at the minimum", version: ControlMinimum, below: false},
		{name: "dev build", version: "dev", below: false},
	}

	for _, bin := range binaries {
		t.Run(bin.name, func(t *testing.T) {
			t.Parallel()

			s := h.Open(t, bin.version)

			if err := s.Instances.CheckBinaryMinimum(t.Context()); err != nil {
				t.Fatalf("CheckBinaryMinimum before the minimum goes up = %v, want nil", err)
			}

			h.Raise(t, s)

			checkBinaryMinimum(t, bin, s.Instances.CheckBinaryMinimum(t.Context()))

			next := h.Successor(t, s)
			if err := next.Instances.CheckBinaryMinimum(t.Context()); err != nil {
				t.Errorf("CheckBinaryMinimum of the successor = %v, want nil", err)
			}
		})
	}
}

// checkBinaryMinimum fails when err is not what CheckBinaryMinimum must
// return for bin after the minimum went up to ControlMinimum.
func checkBinaryMinimum(t *testing.T, bin controlBinary, err error) {
	t.Helper()

	if !bin.below {
		if err != nil {
			t.Errorf("CheckBinaryMinimum with %q = %v, want nil", bin.version, err)
		}

		return
	}

	below, ok := errors.AsType[*schema.MinimumError](err)
	if !ok || !errors.Is(err, schema.ErrBinaryBelowMinimum) {
		t.Fatalf("CheckBinaryMinimum with %q = %v, want a MinimumError", bin.version, err)
	}

	if below.SchemaMinimum != ControlMinimum || below.BinaryVersion != bin.version {
		t.Errorf("CheckBinaryMinimum: error = %+v, want a MinimumError that names %s and %q",
			below, ControlMinimum, bin.version)
	}
}
