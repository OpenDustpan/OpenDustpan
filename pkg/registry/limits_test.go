package registry_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/registry"
)

func TestLimits_refusesNonPositive(t *testing.T) {
	t.Parallel()
	for i := range 6 {
		for _, bad := range []int64{0, -1} {
			v := [6]int64{1, 1, 1, 1, 1, 1}
			v[i] = bad
			if _, err := registry.NewLimits(v[0], v[1], v[2], v[3], v[4], v[5]); !errors.Is(err, registry.ErrInvalid) {
				t.Errorf("limit %d = %d: got %v, want ErrInvalid", i, bad, err)
			}
		}
	}
}
