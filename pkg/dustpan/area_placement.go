package dustpan

import (
	"opendustpan.org/opendustpan/internal/api/pulumi"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/api/tofuunit"
)

// newStackPlacer returns the Placer of the Pulumi adapter: the placement rules
// choose the collection of a new stack, and the collection service puts the
// stack in it. It returns nil when the store keeps no placement rules or no
// collections. A nil Placer turns placement off.
func newStackPlacer(svc services) *pulumi.Placer {
	if svc.placements == nil || svc.collections == nil {
		return nil
	}

	return &pulumi.Placer{Rules: svc.placements, Collections: svc.collections}
}

// newWorkspacePlacer returns the Placer of the two OpenTofu adapters: the
// resolver of the TFE adapter places a workspace by the project of the
// request, else by the first placement rule that matches its name. The
// OpenTofu HTTP backend carries no project, so the resolver serves it with
// the rules alone. It returns nil when the store keeps no placement rules or
// no collections. A nil Placer turns placement off.
func newWorkspacePlacer(svc services) *tofuunit.Placer {
	if svc.placements == nil || svc.collections == nil {
		return nil
	}

	rules := tfe.NewPlacementResolver(svc.placements, svc.collections)

	return &tofuunit.Placer{Rules: rules, Collections: svc.collections}
}
