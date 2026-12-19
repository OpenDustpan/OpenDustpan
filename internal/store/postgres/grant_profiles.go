package postgres

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

var _ interface {
	ProfileFolder(ctx context.Context, obj identity.Object) (string, bool, error)
} = grantReads{q: nil}

// ProfileFolder answers the folder port of the authorizer inside the
// transaction of a grant write: the folder of the live profile that obj names by its ID. An
// unknown namespace or profile, and a deleted profile, answer false.
func (r grantReads) ProfileFolder(ctx context.Context, obj identity.Object) (string, bool, error) {
	// Defense in depth: the authorizer asks only for a profile object. This
	// check stays so that a new caller cannot read a profile by another
	// object, and it does not rely on the authorizer.
	if !obj.IsProfile() {
		return "", false, fmt.Errorf("profile folder of %s: %w", obj, identity.ErrInvalidObject)
	}

	nsID, err := profileNamespaceID(ctx, r.q, obj.Namespace())
	if errors.Is(err, profile.ErrNotFound) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("profile folder of %s: %w", obj, err)
	}

	row, err := liveProfile(ctx, r.q, nsID, profile.ID(obj.ProfileID()))
	if errors.Is(err, profile.ErrNotFound) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("profile folder of %s: %w", obj, err)
	}

	// Defense in depth: the profile store writes only valid names. This
	// check stays so that a row from another source fails closed.
	name, err := profile.ParseName(row.Name)
	if err != nil {
		return "", false, fmt.Errorf("profile folder of %s: %w", obj, err)
	}

	return name.Folder(), true, nil
}
