package service

import (
	"context"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

// ChangeState changes one version in the namespace of the checked address.
func (s *Service) ChangeState(
	ctx context.Context,
	c *Caller,
	move registry.Move,
	reason string,
) error {
	addr, version := move.Address, move.Version
	if err := c.check(); err != nil {
		return err
	}
	obj := identity.NamespaceObject(addr.Namespace)
	if err := s.authorizer.Authorize(ctx, c.Principal, identity.ActionRegistryManage, obj); err != nil {
		return fmt.Errorf("authorize release change: %w", err)
	}
	if err := move.Validate(); err != nil {
		return fmt.Errorf("validate move: %w", err)
	}
	if strings.TrimSpace(reason) == "" || audit.ValidateReason(reason) != nil {
		return fmt.Errorf("%w: release reason", registry.ErrInvalid)
	}
	rec, err := s.namespaces.GetNamespace(ctx, addr.Namespace)
	if err != nil {
		return notFound(err)
	}
	e := s.entry(c, rec.Name, identity.ActionRegistryManage, addr.Label()+"@"+version)
	e.Reason = reason
	if err = s.store.Move(ctx, move, rec.Fence(), e); err != nil {
		return fmt.Errorf("change release state: %w", err)
	}
	return nil
}
