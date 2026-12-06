package tfe

// The placement resolver of the TFE-compatible API. It chooses the collection
// of a new OpenTofu workspace: the project of the request when it names an
// existing collection of the namespace, else the first placement rule that
// matches the workspace name (ADR 329).
//
// The OpenTofu HTTP backend has no project in its protocol, so its Placer
// keeps the plain rules. This package serves the TFE create path, where the
// cloud block carries the project.

import (
	"context"

	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ruleAnyProject is the project part that matches every project. The rules of
// the OpenTofu tool hold it, because a workspace without a project has none.
const ruleAnyProject = "*"

// placementResolver places a new workspace by its project, else by the rules.
// NewPlacementResolver makes one.
type placementResolver struct {
	rules       tofuunit.PlacementRules
	collections tofuunit.PlacementCollections
}

// NewPlacementResolver returns the resolver over rules and collections. It
// returns nil when either port is missing, so a server without placement
// keeps no resolver and makes no workspace.
func NewPlacementResolver(
	rules tofuunit.PlacementRules, collections tofuunit.PlacementCollections,
) *placementResolver {
	if rules == nil || collections == nil {
		return nil
	}

	return &placementResolver{rules: rules, collections: collections}
}

// Place returns the placement of the new workspace name of ns. When project is
// a name of an existing collection of ns, it returns the placement that the
// project chose, with no rule: the project wins over the rules. Otherwise the
// first rule that matches the name places the workspace, and the rules return
// their own error when no rule matches.
func (r *placementResolver) Place(
	ctx context.Context, ns namespace.Name, tool, project, name string,
) (collection.Rule, error) {
	if id, ok := r.projectCollection(ctx, ns, project); ok {
		return projectRule(ns, project, id), nil
	}

	return r.rules.Place(ctx, ns, tool, ruleAnyProject, name)
}

// projectCollection returns the stable ID of the collection that project
// names, with true. It returns false when the project is missing, when it is
// not a valid collection name, and when the namespace holds no collection of
// that name; the rules then place the workspace. The placement that the
// project chose is built by projectRule in placement_audit.go, so the audit
// entry names the project.
func (r *placementResolver) projectCollection(
	ctx context.Context, ns namespace.Name, project string,
) (string, bool) {
	if project == "" || project == ruleAnyProject {
		return "", false
	}

	// Allowlist at the boundary: only a value that is a valid collection name
	// reaches the store read. Any other value names no collection, and the
	// rules place the workspace.
	name, err := collection.ParseName(project)
	if err != nil {
		return "", false
	}

	id, found, err := r.collections.CollectionID(ctx, identity.CollectionObject(ns, name.String()))
	if err != nil || !found {
		return "", false
	}

	// Defense in depth: the store checks the collection ID again on the write
	// of the workspace. This check stays so that a stored ID of an invalid
	// form is refused here, before the caller is authorized on the collection
	// that the ID cannot name again.
	if collection.ValidateCollectionID(id) != nil {
		return "", false
	}

	return id, true
}
