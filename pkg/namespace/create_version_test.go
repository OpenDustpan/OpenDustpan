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

func TestCreateTakesTheVersionThatTheStoreAccepts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		floor, step int64
		tries       int
		want        int64
	}{
		{"no restore", 0, 0, 1, 1},
		{"after a restore", 7, 0, 2, 7},
		{"a restore on every try", 7, 1, 4, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := &floorFake{
				idFake: idFake{storeOnly: storeOnly{}, created: nil}, floor: tc.floor, step: tc.step, tries: 0,
			}

			svc, err := namespace.NewService(namespace.Config{Store: f, Now: nil, Installation: "eu-west"})
			if err != nil {
				t.Fatalf("new service: %v", err)
			}

			ns, err := svc.Create(t.Context(), "acme")
			if f.tries != tc.tries {
				t.Errorf("tries = %d, want %d", f.tries, tc.tries)
			}

			if tc.want == 0 {
				if _, ok := errors.AsType[*namespace.VersionTooLowError](err); !ok || len(f.created) != 0 {
					t.Fatalf("create = %v with %d stored, want the refusal and none", err, len(f.created))
				}

				return
			}

			if err != nil || len(f.created) != 1 || f.created[0] != ns || ns.FailoverVersion != tc.want {
				t.Fatalf("create = %+v, %v, stored %+v, want version %d", ns, err, f.created, tc.want)
			}
		})
	}
}
