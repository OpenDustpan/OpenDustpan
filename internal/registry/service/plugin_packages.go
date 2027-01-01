package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// MaxPluginPackages is the largest limit of a list of plugin packages: the
// limit that the Pulumi CLI sends.
const MaxPluginPackages = 499

// pluginScanPage is the number of namespaces that a list reads at a time.
const pluginScanPage = 100

// reasonListDenied is the reason of the entry of a list that left out a
// namespace.
const reasonListDenied = "a namespace that holds the plugin was left out: the caller has no registry read action"

// PluginPackageList names the plugin of a list by its bare name.
type PluginPackageList struct {
	Name string
	// After is the namespace after which the page starts, or empty for the
	// first page.
	After namespace.Name
	// Limit is 1 to MaxPluginPackages.
	Limit int
}

// PluginPackagePage is one page of a list, in the order of the namespace
// names.
type PluginPackagePage struct {
	Packages []PluginPackage
	// Next is the namespace after which the next page starts, or empty for the
	// last page.
	Next namespace.Name
}

// readableRelease is the release that the latest version selects in a namespace
// that the caller may read.
type readableRelease struct {
	rec namespace.Namespace
	rel registry.Release
}

// ListPluginPackages returns one signed package for each namespace that holds
// the plugin req.Name and that c may read: the version that LatestVersion
// selects. A caller with no active principal record, and a job token, get an
// empty page. It leaves out every other namespace, and neither the page nor its
// Next tells that it did. Each URL writes the entry of its issue. A list that
// left out a namespace writes one denied entry in the installation scope,
// through the denial limiter.
//
// It returns identity.ErrUnauthenticated for a caller with no subject,
// ErrNoSigner for a service with no signer, registry.ErrInvalid for a request
// outside its allowlists, ErrAuthorizeFailed, and an error that wraps
// pluginurl.ErrUnavailable when the session key ring cannot sign now. An error
// gives no package.
func (s *Service) ListPluginPackages(ctx context.Context, c *Caller, req PluginPackageList) (PluginPackagePage, error) {
	none := PluginPackagePage{Packages: nil, Next: ""}

	if c == nil {
		return none, identity.ErrUnauthenticated
	}

	if err := c.check(); err != nil {
		return none, err
	}

	// Defense in depth: the server does not start a registry with no session
	// key ring. This check does not rely on the start check of the server.
	if s.pluginURLs == nil {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonNoSigner)

		return none, ErrNoSigner
	}

	// Defense in depth: the route checks the same allowlists before it calls
	// the service. This check stays so that a new caller cannot reach a store
	// with a request outside them. It does not rely on the route.
	if req.Limit > MaxPluginPackages || registry.CheckPluginNamespacesPage(req.Name, req.After, req.Limit) != nil {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonInvalidRequest)

		return none, fmt.Errorf(
			"%w: the name, the limit or the continuation token of a plugin list",
			registry.ErrInvalid,
		)
	}

	// A caller that a URL cannot be bound to sees no plugin, as in the lookup of
	// one version. The issue of each URL checks it again.
	if _, err := s.issuerOf(ctx, c); err != nil {
		outcome, reason := principalRefusal(err)
		s.denyServerLimitedWith(ctx, c, serverDenial{
			action: identity.ActionRegistryRead, outcome: outcome, reason: reason, changes: nil,
		})

		if errors.Is(err, errPrincipalMoved) {
			return none, nil
		}

		return none, err
	}

	// One release more than the page tells whether a next page exists. The
	// count holds readable releases only, so Next never tells that the server
	// holds a namespace that the caller may not read.
	found, err := s.readableReleases(ctx, c, req)
	if err != nil {
		return none, err
	}

	return s.issuePluginPage(ctx, c, found, req.Limit)
}

func (s *Service) issuePluginPage(
	ctx context.Context,
	c *Caller,
	found []readableRelease,
	limit int,
) (PluginPackagePage, error) {
	none := PluginPackagePage{Packages: nil, Next: ""}
	page := PluginPackagePage{Packages: make([]PluginPackage, 0, len(found)), Next: ""}

	if len(found) > limit {
		found = found[:limit]
		page.Next = found[limit-1].rec.Name
	}

	// Each signed URL needs its own record, even when a later issue fails
	// and the caller receives no page. The record identifies the signed URL.
	for i := range found {
		pkg, err := s.issuePluginURL(ctx, c, found[i].rec, found[i].rel)
		if errors.Is(err, errPrincipalMoved) {
			// The principal disappeared after the first check. Give the same
			// empty page as at that check. The issue recorded the denial.
			return none, nil
		}

		if err != nil {
			return none, err
		}

		page.Packages = append(page.Packages, pkg)
	}

	return page, nil
}

// readableReleases returns at most req.Limit+1 releases of the plugin req.Name,
// one for each namespace after req.After that c may read.
func (s *Service) readableReleases(ctx context.Context, c *Caller, req PluginPackageList) ([]readableRelease, error) {
	scan := pluginScan{found: nil, leftOut: false, more: true, after: req.After}

	for scan.more {
		if err := s.scanNamespaces(ctx, c, req, &scan); err != nil {
			return nil, err
		}
	}

	if scan.leftOut {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonListDenied)
	}

	return scan.found, nil
}

// pluginScan is the state of the reads of one list.
type pluginScan struct {
	found []readableRelease
	// leftOut reports a namespace that the caller may not read.
	leftOut bool
	// more reports that the next read starts after the namespace after.
	more  bool
	after namespace.Name
}

// scanNamespaces reads the next namespaces that hold the plugin of req into
// scan, and stops at req.Limit+1 releases.
func (s *Service) scanNamespaces(ctx context.Context, c *Caller, req PluginPackageList, scan *pluginScan) error {
	names, err := s.store.PluginNamespaces(ctx, req.Name, scan.after, pluginScanPage)
	if err != nil {
		return s.listReadFailed(ctx, c, err)
	}

	scan.more = len(names) == pluginScanPage

	for _, name := range names {
		got, denied, err := s.readableRelease(ctx, c, name, req.Name)
		if err != nil {
			return err
		}

		scan.after = name
		scan.leftOut = scan.leftOut || denied

		if got != nil {
			scan.found = append(scan.found, *got)
		}

		if len(scan.found) > req.Limit {
			scan.more = false

			break
		}
	}

	return nil
}

// readableRelease returns the release that LatestVersion selects for the plugin
// in the namespace name. It returns nil when c may not read the namespace, with
// true, and when the namespace is gone or holds no such release.
func (s *Service) readableRelease(
	ctx context.Context, c *Caller, name namespace.Name, plugin string,
) (*readableRelease, bool, error) {
	err := s.authorizer.Authorize(ctx, c.Principal, identity.ActionRegistryRead, identity.NamespaceObject(name))
	if errors.Is(err, identity.ErrDenied) {
		return nil, true, nil
	}

	if err != nil {
		// Fail closed: the cause goes to the log only, because it can hold the
		// name of a store or a host.
		s.logger.ErrorContext(ctx, "authorizer failed for a plugin list", slog.Any("cause", err))
		s.denyServerLimitedWith(ctx, c, serverDenial{
			action:  identity.ActionRegistryRead,
			outcome: audit.OutcomeFailure,
			reason:  reasonAuthorizeError,
			changes: nil,
		})

		return nil, false, registry.ErrAuthorizeFailed
	}

	rec, err := s.namespaces.GetNamespace(ctx, name)
	if errors.Is(err, namespace.ErrNotFound) {
		return nil, false, nil
	}

	if err != nil {
		return nil, false, s.listReadFailed(ctx, c, err)
	}

	addr := registry.Address{Namespace: rec.Name, Kind: registry.KindPlugin, Name: plugin, System: ""}

	releases, err := s.store.List(ctx, addr)
	if err != nil {
		return nil, false, s.listReadFailed(ctx, c, err)
	}

	rel, ok := pickPluginVersion(releases, LatestVersion)

	// Defense in depth: List reads the address of the request. This check stays
	// so that a store that ignores a part of the address cannot sign a URL of a
	// release at another address.
	if !ok || rel.Address != addr {
		return nil, false, nil
	}

	return &readableRelease{rec: rec, rel: rel}, false, nil
}

// listReadFailed records a failed read of a list and returns the error for the
// caller. The cause goes to the log only.
func (s *Service) listReadFailed(ctx context.Context, c *Caller, err error) error {
	s.denyServerWith(ctx, c, serverDenial{
		action: identity.ActionRegistryRead, outcome: audit.OutcomeFailure, reason: reasonStoreRead, changes: nil,
	})
	s.logger.ErrorContext(ctx, "read failed for a plugin list", slog.Any("cause", err))

	return errReleaseRead
}
