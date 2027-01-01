package profileattachsvc_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/profileattachsvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// brokenProfiles fails each read of a profile.
type brokenProfiles struct{ err error }

func (b brokenProfiles) Get(context.Context, namespace.Name, profile.Ref) (profile.Profile, error) {
	var none profile.Profile

	return none, b.err
}

// brokenReads fails to find the imports of a profile.
type brokenReads struct{ err error }

func (b brokenReads) ReadClosure(
	context.Context, namespace.Name, profile.ID, profile.At, func(context.Context, profile.Profile) error,
) ([]profile.Profile, error) {
	return nil, b.err
}

// TestCheckLocationUnreadable changes the location of a unit whose profile the
// server cannot read. Only a caller with the actions on the whole namespace may.
func TestCheckLocationUnreadable(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	if _, err := f.svc.Attach(t.Context(), caller("bo"), f.request(f.save(t, "aws"))); err != nil {
		t.Fatal(err)
	}

	all := func(context.Context, identity.Action, identity.Object) error { return nil }
	notNamespace := func(_ context.Context, _ identity.Action, obj identity.Object) error {
		if obj.IsNamespace() {
			return identity.ErrDenied
		}

		return nil
	}

	for name, row := range map[string]struct {
		change func(cfg *profileattachsvc.Config, err error)
		err    error
		passes bool
	}{
		"a profile that is gone":     {func(c *profileattachsvc.Config, err error) { c.Profiles = brokenProfiles{err} }, profile.ErrNotFound, true},
		"an import that is gone":     {func(c *profileattachsvc.Config, err error) { c.Reads = brokenReads{err} }, profile.ErrReference, true},
		"a revision that is damaged": {func(c *profileattachsvc.Config, err error) { c.Reads = brokenReads{err} }, profile.ErrInvalid, true},
		"a store that does not answer": {
			func(c *profileattachsvc.Config, err error) { c.Reads = brokenReads{err} }, namespace.ErrUnavailable, false,
		},
	} {
		cfg := f.cfg
		row.change(&cfg, row.err)
		svc := f.build(t, cfg)

		ids, err := svc.CheckLocation(t.Context(), profileattachsvc.LocationChecks{
			Must: all, May: all, First: false,
		}, f.unit)
		if row.passes != (err == nil && len(ids) == 1) || (!row.passes && !errors.Is(err, row.err)) {
			t.Errorf("%s: CheckLocation with every action = %v, %v", name, ids, err)
		}

		_, err = svc.CheckLocation(t.Context(),
			profileattachsvc.LocationChecks{Must: notNamespace, May: all, First: false}, f.unit)
		if errors.Is(err, identity.ErrDenied) != row.passes {
			t.Errorf("%s: CheckLocation with no action on the namespace = %v", name, err)
		}
	}
}
