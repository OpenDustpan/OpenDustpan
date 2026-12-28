package service

import (
	"context"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// checkRead checks that c may read the registry of ns. Each refusal writes
// one entry through the denial limiter: in the log that denyInNamespace selects
// for a refusal of the authorizer, and in the installation scope for a caller
// with no subject.
func (s *Service) checkRead(ctx context.Context, c *Caller, ns namespace.Name) error {
	if err := c.check(); err != nil {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonUnauthenticated)

		return err
	}

	// Defense in depth: the route authorizes registry:read before it calls the
	// service. This check stays so that a new caller of the service, or a route
	// that lost its check, cannot read releases or keys without the action. It
	// does not rely on the route.
	obj := identity.NamespaceObject(ns)
	if err := s.authorizer.Authorize(ctx, c.Principal, identity.ActionRegistryRead, obj); err != nil {
		s.refuseAuthorize(ctx, c, ns, authorizeRefusal{
			action: identity.ActionRegistryRead, denied: reasonReadDenied, err: err,
		})

		return fmt.Errorf("authorize registry read: %w", err)
	}

	return nil
}

// ListKeys returns the keys of the requested namespace to a registry reader.
func (s *Service) ListKeys(ctx context.Context, c *Caller, ns namespace.Name) ([]registry.KeyRecord, error) {
	if err := s.checkRead(ctx, c, ns); err != nil {
		return nil, err
	}
	return s.Keys(ctx, ns)
}

// ShowRelease returns the record in any state, including after revocation.
func (s *Service) ShowRelease(
	ctx context.Context,
	c *Caller,
	addr registry.Address,
	version string,
) (registry.Release, error) {
	if err := s.checkRead(ctx, c, addr.Namespace); err != nil {
		return registry.Release{}, err
	}

	// Defense in depth: the HTTP adapter parses the address and the version,
	// and releaseAt checks the address again. This check stays so that a
	// request that is not valid writes its refusal before any store read. It
	// does not rely on the adapter or on releaseAt.
	if addr.Validate() != nil || registry.ValidateVersion(version) != nil {
		s.denyInNamespace(ctx, c, addr.Namespace, serverDenial{
			action:  identity.ActionRegistryRead,
			outcome: audit.OutcomeDenied,
			reason:  reasonInvalidRequest,
			changes: nil,
		})

		return registry.Release{}, fmt.Errorf("%w: release address or version", registry.ErrInvalid)
	}

	return s.releaseAt(ctx, addr, version)
}

// ListOptions controls whether to include versions outside the index.
type ListOptions struct{ Include bool }

// ListReleases lists all three kinds in a namespace. Only the management
// list can opt into versions that the tool indexes omit.
func (s *Service) ListReleases(
	ctx context.Context,
	c *Caller,
	ns namespace.Name,
	options ListOptions,
) ([]registry.Release, error) {
	if err := s.checkRead(ctx, c, ns); err != nil {
		return nil, err
	}
	if _, err := s.namespaces.GetNamespace(ctx, ns); err != nil {
		s.refuseNamespace(ctx, c, identity.ActionRegistryRead, err)

		return nil, notFound(err)
	}
	var out []registry.Release
	for _, kind := range []registry.Kind{registry.KindProvider, registry.KindModule, registry.KindPlugin} {
		rows, err := s.listKind(ctx, ns, kind, options)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

func (s *Service) listKind(
	ctx context.Context,
	ns namespace.Name,
	kind registry.Kind,
	options ListOptions,
) ([]registry.Release, error) {
	var out []registry.Release
	after := ""
	for {
		addrs, next, err := s.store.Addresses(ctx, ns, kind, after, registry.MaxAddressPage)
		if err != nil {
			return nil, fmt.Errorf("list registry addresses: %w", err)
		}
		for _, addr := range addrs {
			releases, listErr := s.store.List(ctx, addr)
			if listErr != nil {
				return nil, fmt.Errorf("list registry versions: %w", listErr)
			}
			out = append(out, releases...)
		}
		if next == "" {
			break
		}
		after = next
	}
	if !options.Include {
		out = slices.DeleteFunc(out, func(rel registry.Release) bool { return !rel.State.Indexed() })
	}
	return out, nil
}
