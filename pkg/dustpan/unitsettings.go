package dustpan

import (
	"fmt"
	"net/http"

	settingsapi "opendustpan.org/opendustpan/internal/api/settings"
	"opendustpan.org/opendustpan/internal/unitsettingssvc"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// WithUnitSettingsStore sets the store of the settings of units. With it, the
// Git host store (WithGitHostStore) and the runner stores (WithRunners), the
// server serves the unit settings API: the settings of a unit under
// /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/settings, the unit
// defaults of a namespace and the bulk call. Without one of them, the server
// serves none.
func WithUnitSettingsStore(st unitsettings.Store) Option {
	return func(o *settings) { o.unitSettingsStore = st }
}

// triggerAndSettingsHandlers holds the trigger API, the unit settings API and
// the decision record read API. Each is nil when the server lacks what it
// needs.
type triggerAndSettingsHandlers struct {
	triggers        http.Handler
	unitSettings    http.Handler
	decisionRecords http.Handler
}

// newTriggersAndSettingsHandlers builds the trigger API and the unit settings
// API.
func newTriggersAndSettingsHandlers(svc services, cfg *settings, onFailure func()) (triggerAndSettingsHandlers, error) {
	var out triggerAndSettingsHandlers

	triggers, err := newTriggersHandler(svc, cfg, onFailure)
	if err != nil {
		return out, err
	}

	out.triggers = triggers

	handler, ok, err := newUnitSettingsHandler(svc, cfg, onFailure)
	if err != nil {
		return out, err
	}

	if ok {
		out.unitSettings = handler
	}

	records, ok, err := newDecisionRecordsHandler(svc, cfg, onFailure)
	if err != nil {
		return out, err
	}

	if ok {
		out.decisionRecords = records
	}

	return out, nil
}

// newUnitSettingsHandler builds the unit settings API. The bool is false when
// the server lacks the store of the settings, the Git host store, the runner
// stores or the inventory, which the checks of a write read. It answers
// ErrMissingOption when the namespace store keeps no audit entries.
func newUnitSettingsHandler(svc services, cfg *settings, onFailure func()) (http.Handler, bool, error) {
	entries, err := auditStoreOf(cfg)
	if err != nil {
		return nil, false, err
	}

	if cfg.unitSettingsStore == nil || cfg.gitHost.store == nil || cfg.runners == nil ||
		cfg.inventoryReader == nil || svc.namespaces == nil || cfg.authorizer == nil {
		return nil, false, nil
	}

	service, err := unitsettingssvc.New(unitsettingssvc.Config{
		Store: cfg.unitSettingsStore, Fences: jobFences{namespaces: svc.namespaces},
		Connections: cfg.gitHost.store, Pools: cfg.runners, Profiles: profileRevisions(cfg),
		Authorizer: cfg.authorizer, Now: cfg.now,
	})
	if err != nil {
		return nil, false, fmt.Errorf("unit settings service: %w", err)
	}

	execution, err := newExecutionSettings(cfg)
	if err != nil {
		return nil, false, err
	}

	idem, err := idempotencyMiddleware(cfg)
	if err != nil {
		return nil, false, err
	}

	handler, err := settingsapi.NewHandler(settingsapi.Config{
		AddressGate:    routeAddressGate(cfg),
		Namespaces:     svc.namespaces,
		Units:          cfg.inventoryReader,
		Service:        service,
		Execution:      execution,
		Suggestions:    nil,
		Authenticator:  cfg.authenticator,
		Authorizer:     cfg.authorizer,
		Audit:          entries,
		OnAuditFailure: onFailure,
		DenialLimiter:  cfg.denialLimiter,
		Sessions:       cfg.sessionCookies,
		Logger:         cfg.logger,
		Idempotency:    idem,
		Records:        cfg.idempotencyStore,
	})
	if err != nil {
		return nil, false, fmt.Errorf("unit settings api: %w", err)
	}

	return handler, true, nil
}

// profileRevisions returns the reader of the revisions of the profiles, or nil when the
// server keeps none. A nil store must stay a nil interface.
//
//nolint:ireturn // The port is the contract of the result.
func profileRevisions(cfg *settings) unitsettingssvc.Revisions {
	if cfg.profiles.store == nil {
		return nil
	}

	return cfg.profiles.store
}

// newExecutionSettings returns the reader of the execution settings of the units, or nil
// when the server keeps no unit settings: each job then has the default steps of its tool.
func newExecutionSettings(cfg *settings) (*unitsettingssvc.Execution, error) {
	if cfg.unitSettingsStore == nil {
		return nil, nil //nolint:nilnil // No settings: no unit selects a source.
	}

	out, err := unitsettingssvc.NewExecution(cfg.unitSettingsStore, profileRevisions(cfg))
	if err != nil {
		return nil, fmt.Errorf("execution settings: %w", err)
	}

	return out, nil
}
