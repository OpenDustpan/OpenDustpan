package dustpan

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

// storeProfileFolders answers the folder of a profile from the profile
// store, for the chain of a profile object in the authorizer and the reach.
type storeProfileFolders struct {
	store profile.Store
}

// authorizerWithProfiles returns authz with the folder port of the profile
// store. With no profile store it returns authz as it is: then no profile is
// live, and a grant on a profile gives nothing.
func authorizerWithProfiles(authz *access.Authorizer, cfg *settings) *access.Authorizer {
	if cfg.profiles.store == nil {
		return authz
	}

	return authz.WithProfiles(storeProfileFolders{store: cfg.profiles.store})
}

// reachWithProfiles returns reach with the folder port of the profile
// store. With no profile store it returns reach as it is: then the reach of
// a principal with a grant on a profile fails.
func reachWithProfiles(reach access.ReachConfig, cfg *settings) access.ReachConfig {
	if cfg.profiles.store == nil {
		return reach
	}

	return reach.WithProfiles(storeProfileFolders{store: cfg.profiles.store})
}

// ProfileFolder answers the folder of the live profile obj, for the
// authorizer and the reach.
func (s storeProfileFolders) ProfileFolder(ctx context.Context, obj identity.Object) (string, bool, error) {
	// Defense in depth: the authorizer asks only for a profile object, and
	// the object checks its ID. These checks stay so that a new caller
	// cannot read a profile by another object or by a name, and they do not
	// rely on the authorizer.
	if !obj.IsProfile() {
		return "", false, fmt.Errorf("profile folder of %q: %w", obj.String(), identity.ErrInvalidObject)
	}

	id, err := profile.ParseID(obj.ProfileID())
	if err != nil {
		return "", false, fmt.Errorf("profile folder of %q: %w", obj.String(), err)
	}

	p, err := s.store.Get(ctx, obj.Namespace(), profile.RefByID(id))
	if errors.Is(err, profile.ErrNotFound) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("profile folder of %q: %w", obj.String(), err)
	}

	// Defense in depth: the store reads the profile by its namespace and its
	// ID. This check stays so that a store that answers another profile
	// gives no folder.
	if p.ID != id || p.Namespace != obj.Namespace() {
		return "", false, fmt.Errorf("%w: profile folder of %q: the store answered another profile",
			access.ErrInvalid, obj.String())
	}

	return p.Name.Folder(), true, nil
}
