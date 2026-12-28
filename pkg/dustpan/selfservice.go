package dustpan

import (
	"context"
	"fmt"
	"net/http"
	"time"

	selfserviceapi "opendustpan.org/opendustpan/internal/api/selfservice"
	"opendustpan.org/opendustpan/internal/expr"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/selfservicesvc"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// selfServiceSettings holds the store of the blueprints of the self-service API.
type selfServiceSettings struct {
	// store keeps the blueprints, or is nil. Without it the server serves no
	// blueprint route.
	store selfservice.BlueprintStore
}

// WithSelfServiceBlueprints sets the store of the blueprints of the
// self-service API. With it, the server serves the blueprint routes under
// /api/dustpan/v1/self-service/blueprints. Without it, the server serves none
// of them. Grants apply at namespace level today: a blueprint action is
// checked on the namespace that holds the blueprint.
func WithSelfServiceBlueprints(st selfservice.BlueprintStore) Option {
	return func(o *settings) { o.selfService.store = st }
}

// funcClock reads the time of the server from its clock function.
type funcClock struct {
	now func() time.Time
}

// Now implements selfservicesvc.Clock.
func (c funcClock) Now() time.Time {
	return c.now()
}

// blueprintCollections finds the collection of a blueprint by its stable ID.
type blueprintCollections struct {
	collections *collection.Service
}

// CollectionName implements selfservicesvc.Collections. It reads the list of the
// namespace, so a collection of another namespace is never found.
func (c blueprintCollections) CollectionName(
	ctx context.Context, ns namespace.Name, id string,
) (collection.Name, error) {
	if c.collections == nil {
		return "", fmt.Errorf("collection %s: %w", id, collection.ErrNotFound)
	}

	all, err := c.collections.List(ctx, ns)
	if err != nil {
		return "", fmt.Errorf("list the collections of %s: %w", ns, err)
	}

	for i := range all {
		if all[i].ID == id {
			return all[i].Ref.Name, nil
		}
	}

	return "", fmt.Errorf("collection %s: %w", id, collection.ErrNotFound)
}

// newSelfServiceHandler builds the blueprint API over the store of cfg. The
// Expr engine takes its run slots from one limiter, which this server makes
// for itself: it compiles each expression of a publish with it.
func newSelfServiceHandler(svc services, cfg *settings, onFailure func()) (http.Handler, error) {
	neutralAudit, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	evaluator, err := expr.New(expr.NewLimiter())
	if err != nil {
		return nil, fmt.Errorf("self-service expression engine: %w", err)
	}

	blueprints, err := selfservicesvc.New(selfservicesvc.Config{
		Store:       cfg.selfService.store,
		Authorizer:  selfserviceapi.NewNamespaceAuthorizer(cfg.authorizer),
		Evaluator:   evaluator,
		Clock:       funcClock{now: cfg.now},
		Audit:       neutralAudit,
		Fences:      namespaceFences{namespaces: svc.namespaces},
		Collections: blueprintCollections{collections: svc.collections},
	})
	if err != nil {
		return nil, fmt.Errorf("self-service blueprint service: %w", err)
	}

	handler, err := selfserviceapi.NewHandler(selfserviceapi.Config{
		AddressGate:    routeAddressGate(cfg),
		Blueprints:     blueprints,
		Authenticator:  cfg.authenticator,
		Authorizer:     cfg.authorizer,
		Audit:          neutralAudit,
		Namespaces:     svc.namespaces,
		OnAuditFailure: onFailure,
		DenialLimiter:  cfg.denialLimiter,
		Sessions:       cfg.sessionCookies,
		Logger:         cfg.logger,
		Now:            cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("self-service api: %w", err)
	}

	return handler, nil
}
