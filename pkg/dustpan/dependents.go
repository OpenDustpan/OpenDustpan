package dustpan

import (
	inventoryapi "opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/internal/graph/unitfacts"
	"opendustpan.org/opendustpan/internal/graphaccess"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
)

func dependentSources(cfg *settings, collections access.CollectionUnits) inventoryapi.DependentSources {
	store, ok := cfg.inventoryReader.(interface {
		graph.EdgeReader
		unitfacts.Store
		access.ReviewStore
		audit.ServerStore
	})
	if !ok {
		return nil
	}
	ports := graphaccess.Ports{
		Authorizer:  cfg.authorizer,
		Collections: collections,
		Store:       store,
		Audit:       store,
		Now:         cfg.now,
	}
	return func(caller identity.Principal) graph.Sources {
		return graph.Sources{
			Edges:  store,
			Units:  unitfacts.New(store),
			Access: graphaccess.New(ports, caller),
			Now:    cfg.now,
		}
	}
}
