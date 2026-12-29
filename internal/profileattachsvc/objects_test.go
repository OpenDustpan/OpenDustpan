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

// TestStoreObjectsOfAnotherNamespace proves that the finder itself refuses the
// objects of another namespace, with no help from the service.
func TestStoreObjectsOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	for kind, id := range map[profile.AttachmentKind]string{
		profile.AttachmentUnit: f.unit.UnitID(), profile.AttachmentCollection: f.coll.CollectionID(),
	} {
		if got, err := f.cfg.Objects.ObjectByID(t.Context(), "acme", kind, id); err != nil ||
			got.Namespace() != "acme" {
			t.Errorf("%s in its namespace = %v, %v, want the object", kind, got, err)
		}

		if _, err := f.cfg.Objects.ObjectByID(t.Context(), "other", kind, id); !errors.Is(
			err,
			profile.ErrUnknownObject,
		) {
			t.Errorf("%s from another namespace = %v, want ErrUnknownObject", kind, err)
		}
	}
}

// foreignObjects is a finder with an error: it gives obj for each request.
type foreignObjects struct{ obj identity.Object }

func (o foreignObjects) ObjectByID(
	context.Context, namespace.Name, profile.AttachmentKind, string,
) (identity.Object, error) {
	return o.obj, nil
}

// TestAttachRefusesAForeignObjectOfTheFinder proves that the service itself
// refuses an object with the right ID in another namespace.
func TestAttachRefusesAForeignObjectOfTheFinder(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.save(t, "app")

	foreign, err := identity.UnitObject(f.unit.Tool(), "other", f.unit.UnitName())
	if err != nil {
		t.Fatal(err)
	}

	cfg := f.cfg
	cfg.Objects = foreignObjects{obj: foreign.WithUnitID(f.unit.UnitID())}

	var req profileattachsvc.Request

	req.Namespace, req.Profile = "acme", profile.RefByID(p.ID)
	req.Kind, req.ObjectID, req.Position = profile.AttachmentUnit, f.unit.UnitID(), 1

	if _, err = f.build(t, cfg).Attach(t.Context(), caller("maker"), req); !errors.Is(err, profile.ErrUnknownObject) {
		t.Errorf("Attach = %v, want ErrUnknownObject", err)
	}
}
