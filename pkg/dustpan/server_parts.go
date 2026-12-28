package dustpan

import (
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/pkg/audit"
)

// serverParts holds what assemble puts into the Server: the metrics, the audit
// shipper, the adapters, the handlers of the routes and the workers.
type serverParts struct {
	observed *metrics.ServerMetrics
	shipper  *audit.Shipper
	mount    adapters
	handlers routeHandlers
	workers  assembleWorkersOut
}

// buildServerParts builds the parts in the order of their dependencies. It can
// change svc, as prepareBackground does. The first error stops it.
func buildServerParts(
	cfg *settings, base baseurl.Resolver, svc *services, early earlyParts,
) (serverParts, error) {
	var none serverParts

	observed, shipper, err := prepareBackground(cfg, svc)
	if err != nil {
		return none, err
	}

	mount, err := newAdapters(*svc, cfg, base, early, observed)
	if err != nil {
		return none, err
	}

	handlers, err := gatedRoutes(&mount, cfg, svc, observed)
	if err != nil {
		return none, err
	}

	workers, err := assembleWorkers(cfg, *svc, observed)
	if err != nil {
		return none, err
	}

	return serverParts{observed: observed, shipper: shipper, mount: mount, handlers: handlers, workers: workers}, nil
}
