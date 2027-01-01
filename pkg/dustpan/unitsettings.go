package dustpan

import (
	"fmt"
	"net/http"

	settingsapi "opendustpan.org/opendustpan/internal/api/settings"
	"opendustpan.org/opendustpan/internal/profileattachsvc"
	"opendustpan.org/opendustpan/internal/unitsettingssvc"
	"opendustpan.org/opendustpan/pkg/audit"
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

	if !hasUnitSettingsPorts(svc, cfg) {
		return nil, false, nil
	}

	service, err := unitsettingssvc.New(unitsettingssvc.Config{
		Store: cfg.unitSettingsStore, Fences: jobFences{namespaces: svc.namespaces},
		Connections: cfg.gitHost.store, Pools: cfg.runners, Profiles: cfg.profiles.store,
		Authorizer: cfg.authorizer, Now: cfg.now,
		// No part of the server applies before the merge.
		PreMergeApply: false,
	})
	if err != nil {
		return nil, false, fmt.Errorf("unit settings service: %w", err)
	}

	execution, _, err := newExecutionSettings(cfg)
	if err != nil {
		return nil, false, err
	}

	idem, err := idempotencyMiddleware(cfg)
	if err != nil {
		return nil, false, err
	}

	config := settingsapi.Config{
		AddressGate:    routeAddressGate(cfg),
		Namespaces:     svc.namespaces,
		Units:          cfg.inventoryReader,
		Service:        service,
		Collections:    svc.collections,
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
		Coverage:       nil,
	}

	if coverErr := setCoverage(&config, svc, cfg, entries); coverErr != nil {
		return nil, false, coverErr
	}

	handler, err := settingsapi.NewHandler(config)
	if err != nil {
		return nil, false, fmt.Errorf("unit settings api: %w", err)
	}

	return handler, true, nil
}

// hasUnitSettingsPorts reports whether the server has the stores that the
// unit settings service and the checks of a write read.
func hasUnitSettingsPorts(svc services, cfg *settings) bool {
	return cfg.unitSettingsStore != nil && cfg.gitHost.store != nil && cfg.runners != nil &&
		cfg.inventoryReader != nil && svc.namespaces != nil && cfg.authorizer != nil
}

// newExecutionSettings returns the reader of the execution settings of the units. The bool
// is false when the server keeps no unit settings: each job then has the default steps of
// its tool. The reader refuses the source profile when the server keeps no profiles.
func newExecutionSettings(cfg *settings) (*unitsettingssvc.Execution, bool, error) {
	if cfg.unitSettingsStore == nil {
		return nil, false, nil
	}

	out, err := unitsettingssvc.NewExecution(cfg.unitSettingsStore, cfg.profiles.store)
	if err != nil {
		return nil, false, fmt.Errorf("execution settings: %w", err)
	}

	return out, true, nil
}

// setCoverage gives the API the check of the profiles that cover a unit. The nil
// interface stays for a server with no profiles.
func setCoverage(config *settingsapi.Config, svc services, cfg *settings, entries audit.Store) error {
	if cfg.profiles.store == nil {
		return nil
	}

	coverage, err := newProfileCoverage(svc, cfg, entries)
	if err != nil {
		return err
	}

	config.Coverage = coverage

	return nil
}

// newProfileCoverage returns the check of the profiles that cover a unit, for a
// server with a profile store.
func newProfileCoverage(svc services, cfg *settings, entries audit.Store) (*profileattachsvc.Service, error) {
	profiles, err := sharedProfileService(svc, cfg)
	if err != nil {
		return nil, err
	}

	var in profileInputs

	in.store, in.attachments, in.entries = cfg.profiles.store, cfg.profiles.attachments, cfg.namespaceStore
	in.authorizer, in.now = cfg.authorizer, cfg.now

	return newProfileAttachments(in, profiles, entries)
}
