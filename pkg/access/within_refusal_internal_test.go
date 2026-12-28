package access

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// This file is in package access, not access_test, only because it reads the
// reach ports of the copy that within returns. The other tests of the cover
// check are black-box.

// poolTrip counts the reads that reach a pool port.
type poolTrip struct{ reads int }

type tripPrincipals struct {
	PrincipalNamespaces

	trip *poolTrip
}

func (p tripPrincipals) GetPrincipal(context.Context, string) (principal.Principal, error) {
	p.trip.reads++

	return principal.Principal{
		CreatedAt: time.Time{}, UpdatedAt: time.Time{}, DisabledAt: time.Time{}, ID: "", Subject: "",
		DisplayName: "", Kind: "", Source: "", Namespace: "", GroupCount: 0, BreakGlass: false,
	}, nil
}

func (p tripPrincipals) ListNamespacePrincipals(
	context.Context, namespace.Name, principal.Query,
) ([]principal.Principal, int64, error) {
	p.trip.reads++

	return nil, 0, nil
}

type tripUnits struct {
	Units

	trip *poolTrip
}

func (u tripUnits) UnitID(context.Context, identity.Object) (string, bool, error) {
	u.trip.reads++

	return "", false, nil
}

func (u tripUnits) UnitObjects(context.Context, []string) (map[string]identity.Object, error) {
	u.trip.reads++

	return map[string]identity.Object{}, nil
}

type tripCollections struct {
	UnitCollections

	trip *poolTrip
}

func (c tripCollections) CollectionOf(context.Context, identity.Object) (string, bool, error) {
	c.trip.reads++

	return "", false, nil
}

func (c tripCollections) CollectionID(context.Context, identity.Object) (string, bool, error) {
	c.trip.reads++

	return "", false, nil
}

// grantOnlyReads implements GrantReads and no other read of ReachReads.
type grantOnlyReads struct{ GrantReads }

// TestWithinRefusesEveryReachPortWhenReadsLackReach proves, for each reach
// port, that the copy that within returns refuses a read with
// errNoReachReadInWrite when the reads do not implement ReachReads, and that
// the read does not reach the pool port of the service. It fails when a port
// of the else branch is the pool port of the service. A black-box grant test
// cannot show this for the principal port: the directory read of the cover
// check fails first.
func TestWithinRefusesEveryReachPortWhenReadsLackReach(t *testing.T) {
	t.Parallel()

	trip := &poolTrip{reads: 0}
	s := &Service{
		store: nil, directory: nil, namespaces: nil, now: nil, newID: nil, bootstrap: nil, settings: nil,
		limits: nil, holder: nil, accessLimits: nil, trustFresh: freshstep.Guard{},
		authz: &Authorizer{
			store:       nil,
			callers:     nil,
			collections: nil,
			units:       nil,
			principals:  nil,
			profiles:    nil,
			settings:    nil,
			now:         nil,
			chains:      nil,
		},
		reach: ReachConfig{
			Grants: nil, Roles: nil, Callers: nil, Settings: nil,
			Principals:  tripPrincipals{PrincipalNamespaces: nil, trip: trip},
			Units:       tripUnits{Units: nil, trip: trip},
			Collections: tripCollections{UnitCollections: nil, trip: trip},
			Now:         nil,
			profiles:    nil,
		},
	}

	obj := identity.PrincipalObject("prn-x")
	w, ctx := s.within(t.Context(), grantOnlyReads{GrantReads: nil}, obj, []identity.Object{obj})
	unit := obj

	for name, read := range map[string]func() error{
		"principals GetPrincipal": func() error {
			_, err := w.reach.Principals.GetPrincipal(ctx, "prn-x")

			return err
		},
		"principals ListNamespacePrincipals": func() error {
			_, _, err := w.reach.Principals.ListNamespacePrincipals(ctx, "acme", principal.Query{After: "", Low: "", High: "", Limit: 1, InstallationOnly: false})

			return err
		},
		"units UnitID": func() error {
			_, _, err := w.reach.Units.UnitID(ctx, unit)

			return err
		},
		"units UnitObjects": func() error {
			_, err := w.reach.Units.UnitObjects(ctx, []string{"stk-x"})

			return err
		},
		"collections CollectionOf": func() error {
			_, _, err := w.reach.Collections.CollectionOf(ctx, unit)

			return err
		},
		"collections CollectionID": func() error {
			_, _, err := w.reach.Collections.CollectionID(ctx, unit)

			return err
		},
		"directory GetPrincipal": func() error {
			_, err := w.directory.GetPrincipal(ctx, "prn-x")

			return err
		},
	} {
		if err := read(); !errors.Is(err, errNoReachReadInWrite) {
			t.Errorf("%s error = %v, want errNoReachReadInWrite", name, err)
		}
	}

	if trip.reads != 0 {
		t.Errorf("pool port reads = %d, want 0", trip.reads)
	}
}
