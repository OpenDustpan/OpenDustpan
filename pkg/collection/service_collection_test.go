package collection_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
)

var errCollectionLookup = errors.New("collection lookup failed")

type failingUnitCollection struct {
	collection.Store

	err error
}

func (s failingUnitCollection) UnitCollection(
	_ context.Context, _ collection.UnitRef, _ string,
) (collection.Ref, error) {
	return collection.Ref{}, s.err
}

func TestCollectionOfFailsClosedWithStableID(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name      string
		lookupErr error
		id        string
		want      error
	}{
		{name: "name only missing unit", lookupErr: collection.ErrUnitNotFound, id: "", want: nil},
		{
			name:      "missing stable ID",
			lookupErr: collection.ErrUnitNotFound,
			id:        "stk-1",
			want:      collection.ErrUnitNotFound,
		},
		{name: "lookup error", lookupErr: errCollectionLookup, id: "stk-1", want: errCollectionLookup},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			svc, err := collection.NewService(collection.Config{
				Store:      failingUnitCollection{Store: nil, err: tc.lookupErr},
				Namespaces: placementNamespaces{Store: nil},
				Now:        nil,
			})
			if err != nil {
				t.Fatal(err)
			}

			name, found, err := svc.CollectionOf(t.Context(), unit.WithUnitID(tc.id))
			if name != "" || found || !errors.Is(err, tc.want) {
				t.Fatalf("CollectionOf = %q, %t, %v; want empty, false, %v", name, found, err, tc.want)
			}
		})
	}
}
