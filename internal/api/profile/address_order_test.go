package profile_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	apiprofile "opendustpan.org/opendustpan/internal/api/profile"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// switchAuthz asks next until refuse is set, and then refuses every check as
// the IP allowlist gate does for a client address outside the allowlist.
type switchAuthz struct {
	next   identity.Authorizer
	refuse *atomic.Bool
}

func (s switchAuthz) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if s.refuse.Load() {
		return errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed)
	}

	if err := s.next.Authorize(ctx, p, action, obj); err != nil {
		return fmt.Errorf("next authorizer: %w", err)
	}

	return nil
}

func (s switchAuthz) ListObjects(
	ctx context.Context,
	p identity.Principal,
	action identity.Action,
) (identity.Scope, error) {
	if s.refuse.Load() {
		return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil},
			errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed)
	}

	scope, err := s.next.ListObjects(ctx, p, action)
	if err != nil {
		return scope, fmt.Errorf("next authorizer: %w", err)
	}

	return scope, nil
}

// TestAddressRefusalHidesWhatExists proves that a client address outside the
// IP allowlist gets the same 403 for a profile that exists, for a profile
// that does not exist and for a namespace that does not exist. The answer
// names none of them.
func TestAddressRefusalHidesWhatExists(t *testing.T) {
	t.Parallel()

	refuse := &atomic.Bool{}

	f := buildFixtureWith(t, noMiddleware, func(cfg *apiprofile.Config, _ *sqlite.Store, _ *namespace.Service) {
		cfg.Authorizer = switchAuthz{next: cfg.Authorizer, refuse: refuse}
	})

	known := f.create(t, "deploy", minimalDoc)

	refuse.Store(true)

	for _, path := range []string{
		base + "/" + known.ID,
		base + "/pfl-absent",
		"/api/dustpan/v1/namespaces/absent/profiles/" + known.ID,
	} {
		got := f.do(t, get("admin", path))
		errcodetest.Check(t, got.code, []byte(got.body), errcodetest.Cause{
			Name: "read " + path, Err: nil, Code: errcode.AccessIPNotAllowed, Message: "forbidden", Fixed: true,
		})

		for _, named := range []string{"absent", known.ID, "pfl-absent"} {
			if strings.Contains(got.body, named) {
				t.Errorf("read %s: the refusal names %q: %s", path, named, got.body)
			}
		}
	}
}
