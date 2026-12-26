package dustpan

import (
	"errors"
	"fmt"
	"net/http"

	decisionrecordapi "opendustpan.org/opendustpan/internal/api/decisionrecord"
	"opendustpan.org/opendustpan/internal/gatepasssvc"
	"opendustpan.org/opendustpan/pkg/gate"
)

// newDecisionRecordsHandler builds the decision records API: the read routes
// of the decision records that the gates write, and the route that issues a
// break-glass pass. It returns nil when the
// store keeps no gates, because a server without gates writes no decision
// record: a record of another server has nothing to read here. The routes
// stay unmounted, as with the gate configuration, and the bool is false. A failure to build the
// handler is an error: the server does not start with the routes missing.
func newDecisionRecordsHandler(svc services, cfg *settings, onFailure func()) (http.Handler, bool, error) {
	store, ok := cfg.namespaceStore.(gate.Store)
	if !ok {
		return nil, false, nil
	}

	neutralAudit, err := auditStoreOf(cfg)
	if err != nil {
		return nil, false, fmt.Errorf("decision records: audit store: %w", err)
	}

	passes, err := newGatePassService(svc, cfg, store)
	if err != nil {
		return nil, false, err
	}

	idem, err := idempotencyMiddleware(cfg)
	if err != nil {
		return nil, false, err
	}

	handler, err := decisionrecordapi.NewHandler(decisionrecordapi.Config{
		AddressGate:    routeAddressGate(cfg),
		Namespaces:     svc.namespaces,
		Records:        store.Records(),
		Passes:         passes,
		Authenticator:  cfg.authenticator,
		Authorizer:     cfg.authorizer,
		Audit:          neutralAudit,
		OnAuditFailure: onFailure,
		DenialLimiter:  cfg.denialLimiter,
		Sessions:       cfg.sessionCookies,
		Idempotency:    idem,
		Logger:         cfg.logger,
	})
	if err != nil {
		return nil, false, fmt.Errorf("decision records: handler: %w", err)
	}

	return handler, true, nil
}

// errNoPassStore reports a store that keeps gates and no break-glass passes.
var errNoPassStore = errors.New("the namespace store keeps gates and no break-glass passes")

// newGatePassService builds the service that issues the break-glass passes of
// the gates in error.
func newGatePassService(svc services, cfg *settings, store gate.Store) (*gatepasssvc.Service, error) {
	passes, ok := store.(gate.BreakGlassStore)
	if !ok {
		return nil, fmt.Errorf("%w: %w", ErrMissingOption, errNoPassStore)
	}

	principals := principalStoreOf(cfg)
	if principals == nil {
		return nil, fmt.Errorf("%w: %w", ErrMissingOption, errGateParts)
	}

	policies, err := newSessionPolicyService(cfg)
	if err != nil {
		return nil, err
	}

	// A nil *session.Policies must not become a non-nil interface.
	var window gatepasssvc.SessionPolicy
	if policies != nil {
		window = policies
	}

	out, err := gatepasssvc.New(gatepasssvc.Config{
		Records: store.Records(), Passes: passes, Subjects: principalSubjects{principals: principals},
		Fences: namespaceFences{namespaces: svc.namespaces}, Authorizer: cfg.authorizer,
		Sessions: window, Now: cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("break-glass passes: %w", err)
	}

	return out, nil
}
