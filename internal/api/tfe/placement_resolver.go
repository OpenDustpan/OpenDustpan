package tfe

// The placement resolver of the TFE-compatible API. It chooses the collection
// of a new OpenTofu workspace: the project of the request when it names an
// existing collection of the namespace, else the first placement rule that
// matches the workspace name.
//
// The OpenTofu HTTP backend has no project in its protocol, so its Placer
// keeps the plain rules. This package serves the TFE create path, where the
// cloud block carries the project.

import (
	"context"
	"fmt"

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
	id, ok, err := r.projectCollection(ctx, ns, project)
	if err != nil {
		// A store error fails closed: the rules do not place the workspace
		// when the store could not answer whether the project names a
		// collection. The Placer records the refusal.
		return collection.Rule{}, fmt.Errorf("read the collection of project %q: %w", project, err)
	}

	if ok {
		return projectRule(ns, project, id), nil
	}

	return r.rules.Place(ctx, ns, tool, ruleAnyProject, name)
}

// skipProjectLookup reports whether project can never name a collection, so
// that the store read is skipped: the empty project and the any-project
// pattern.
func skipProjectLookup(project string) bool {
	return project == "" || project == ruleAnyProject
}

// projectCollection returns the stable ID of the collection that project
// names, with true. It returns false and no error when the project is missing,
// when it is not a valid collection name, and when the namespace holds no
// collection of that name; the rules then place the workspace. It returns the
// error of the store when the store cannot answer, and the caller refuses. The placement that the
// project chose is built by projectRule in placement_audit.go, so the audit
// entry names the project.
func (r *placementResolver) projectCollection(
	ctx context.Context, ns namespace.Name, project string,
) (string, bool, error) {
	// Defense in depth: collection.ParseName below refuses both values too.
	// This early return stays so that a change of the name rules cannot send
	// an empty project or the any-project pattern to the store read.
	if skipProjectLookup(project) {
		return "", false, nil
	}

	// Allowlist at the boundary: only a value that is a valid collection name
	// reaches the store read. Any other value names no collection, and the
	// rules place the workspace.
	name, parsed := parseCollectionName(project)
	if !parsed {
		return "", false, nil
	}

	id, found, err := r.collections.CollectionID(ctx, identity.CollectionObject(ns, name.String()))
	if err != nil {
		return "", false, fmt.Errorf("collection id: %w", err)
	}

	if !found {
		return "", false, nil
	}

	// Defense in depth: the store checks the collection ID again on the write
	// of the workspace. This check stays so that a stored ID of an invalid
	// form is refused here, before the caller is authorized on the collection
	// that the ID cannot name again.
	if !validCollectionID(id) {
		return "", false, nil
	}

	return id, true, nil
}

// parseCollectionName returns the name that project holds, with true. It
// returns false when project is not a valid collection name.
func parseCollectionName(project string) (collection.Name, bool) {
	name, err := collection.ParseName(project)

	return name, err == nil
}

// validCollectionID reports whether id has the form of a collection ID.
func validCollectionID(id string) bool {
	return collection.ValidateCollectionID(id) == nil
}
