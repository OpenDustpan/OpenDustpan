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
			values := registry.LimitValues{
				Request:   v[0],
				Unpacked:  v[1],
				Files:     v[2],
				File:      v[3],
				Expansion: v[4],
				Manifest:  v[5],
			}
			if _, err := registry.NewLimits(values); !errors.Is(err, registry.ErrInvalid) {
				t.Errorf("limit %d = %d: got %v, want ErrInvalid", i, bad, err)
			}
		}
	}
}
