package dustpan

import (
	inventoryapi "opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type holdReleaseStore interface {
	StorePorts
	audit.Store
	changeholdsvc.CommitStore
	changeholdsvc.DeletedCommitStore
	changeholdsvc.PreviewStore
}

// holdReleaseInputs keeps the configurations accepted by the ordinary
// services and the wrapped authorizer used for manual locks. A release must
// never take its journal or its authority from a second server.
type holdReleaseInputs struct {
	authorizer identity.Authorizer
	store      holdReleaseStore
	denials    audit.Store
	states     *workspace.Config
	writer     *stack.UpdatesConfig
}

// holdReleaseInputsOf leaves ordinary services available on custom stores.
// Only a single built-in handle can commit the audit and state together.
func holdReleaseInputsOf(
	cfg *settings, authz identity.Authorizer, states *workspace.Config, writer *stack.UpdatesConfig,
) *holdReleaseInputs {
	handle := cfg.builtinStore.handle
	if handle == nil || cfg.jobStore == nil || cfg.jobStore != cfg.builtinStore.jobs {
		return nil
	}
	store := holdStoreOf(handle)
	if store == nil || !sameHoldAuthority(cfg, store) || states == nil || states.Namespaces == nil ||
		cfg.denialLimiter == nil {
		return nil
	}
	rec, err := refusal.New(authz, store, states.Namespaces, cfg.logger, nil)
	if err != nil {
		return nil
	}
	return &holdReleaseInputs{
		authorizer: authz, store: store, states: states, writer: writer,
		denials: rec.WithLimiter(cfg.denialLimiter).FencedDenials(),
	}
}

func holdStoreOf(handle *BuiltinStore) holdReleaseStore {
	var store holdReleaseStore
	switch st := handle.StorePorts.(type) {
	case *sqlite.Store:
		if st == nil {
			return nil
		}
		store = st
	case *postgres.Store:
		if st == nil {
			return nil
		}
		store = st
	default:
		return nil
	}
	return store
}

func sameHoldAuthority(cfg *settings, store holdReleaseStore) bool {
	return cfg.namespaceStore == store && cfg.inventoryReader == store && cfg.secretKeys == store &&
		cfg.ipAllowlists != nil && cfg.ipAllowlists.store == store
}

func (in *holdReleaseInputs) sameStateStore() bool {
	s, w, st := in.states, in.writer, in.store
	return s != nil && w != nil && w.Journal != nil && s.Namespaces != nil && s.Namespaces == w.Namespaces &&
		s.Workspaces == st && s.States == st && w.Stacks == st && w.Updates == st && w.Checkpoints == st && w.Events == st
}

// newHoldReleaseService only constructs the checked entry point. The caller
// must still resolve the unit and check read access before calling Release.
func newHoldReleaseService(in *holdReleaseInputs) (*changeholdsvc.AuthorizedService, error) {
	if in == nil || in.authorizer == nil || in.store == nil || in.denials == nil || !in.sameStateStore() {
		return nil, changeholdsvc.ErrMissingDependency
	}
	guard := changeholdsvc.ReleaseGuard{Authorizer: in.authorizer, Audit: in.denials}
	return changeholdsvc.NewReleaseServiceWithJournal(guard, in.states, in.store, in.writer), nil
}

func inventoryWithHolds(svc services, cfg *settings, onFailure func()) (*inventoryapi.Handler, error) {
	if svc.holdRelease == nil {
		return newInventoryHandler(svc, cfg, onFailure)
	}
	return newHoldReleaseAPI(&svc, cfg, onFailure)
}

func serverHoldService(svc *services, cfg *settings) (*changeholdsvc.AuthorizedService, error) {
	if svc == nil || cfg == nil || svc.holdRelease == nil {
		return nil, changeholdsvc.ErrMissingDependency
	}
	in := svc.holdRelease
	release, err := newHoldReleaseService(in)
	if err != nil {
		return nil, err
	}
	if svc.namespaces != in.states.Namespaces || !sameHoldAuthority(cfg, in.store) ||
		svc.stateWrite.svc == nil || svc.stateWrite.svc != cfg.accessLimits.svc || svc.stateWrite.guard != svc.stateWrite.svc {
		return nil, changeholdsvc.ErrMissingDependency
	}
	return release, nil
}

func newHoldReleaseAPI(svc *services, cfg *settings, onFailure func()) (*inventoryapi.Handler, error) {
	release, err := serverHoldService(svc, cfg)
	if err != nil {
		return nil, err
	}
	in := svc.holdRelease
	handler, err := newInventoryHandler(*svc, cfg, onFailure)
	if err != nil {
		return nil, err
	}
	guard := changeholdsvc.ReleaseGuard{Authorizer: in.authorizer, Audit: in.denials}
	deleted := changeholdsvc.NewDeletedReleaseService(guard, in.store).WithWorkspaceState(*in.states)
	return handler.HoldAPIWithDeleted(in.store, in.denials, release, deleted)
}
