package namespace_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// floorFake is a namespace.Store that refuses a version below its floor, and
// raises the floor by step after each refusal, as a restore between two tries.
type floorFake struct {
	idFake

	floor, step int64
	tries       int
}

func (f *floorFake) CreateNamespace(ctx context.Context, ns namespace.Namespace) error {
	f.tries++

	if ns.FailoverVersion < f.floor {
		err := &namespace.VersionTooLowError{Version: ns.FailoverVersion, Least: f.floor}
		f.floor += f.step

		return err
	}

	return f.idFake.CreateNamespace(ctx, ns)
}

// newFloorService returns a service on a floorFake.
func newFloorService(t *testing.T, floor, step int64) (*namespace.Service, *floorFake) {
	t.Helper()

	f := new(floorFake)
	f.floor, f.step = floor, step

	svc, err := namespace.NewService(namespace.Config{Store: f, Now: nil, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return svc, f
}

func TestCreateTakesTheVersionThatTheStoreAccepts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		floor int64
		tries int
		want  int64
	}{
		{"no restore", 0, 1, 1},
		{"after a restore", 7, 2, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc, f := newFloorService(t, tc.floor, 0)

			ns, err := svc.Create(t.Context(), "acme")
			if err != nil || f.tries != tc.tries {
				t.Fatalf("create = %v after %d tries, want nil after %d", err, f.tries, tc.tries)
			}

			if len(f.created) != 1 || f.created[0] != ns || ns.FailoverVersion != tc.want {
				t.Fatalf("create = %+v, stored %+v, want version %d", ns, f.created, tc.want)
			}
		})
	}
}

// TestCreateStopsWhenEachTryMeetsARestore proves that Create ends: a store
// that raises its least version after each refusal gets four tries.
func TestCreateStopsWhenEachTryMeetsARestore(t *testing.T) {
	t.Parallel()

	svc, f := newFloorService(t, 7, 1)

	_, err := svc.Create(t.Context(), "acme")
	if _, ok := errors.AsType[*namespace.VersionTooLowError](err); !ok {
		t.Errorf("create = %v, want the refusal of the store", err)
	}

	if f.tries != 4 || len(f.created) != 0 {
		t.Errorf("%d tries and %d stored, want 4 and 0", f.tries, len(f.created))
	}
}
