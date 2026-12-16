package service

import (
	"context"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

func (s *Service) checkRead(ctx context.Context, c *Caller, ns namespace.Name) error {
	if err := c.check(); err != nil {
		return err
	}
	obj := identity.NamespaceObject(ns)
	if err := s.authorizer.Authorize(ctx, c.Principal, identity.ActionRegistryRead, obj); err != nil {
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
