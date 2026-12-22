package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agentsvc"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/secret"
)

// newAgentService builds the service of the model connection from the
// namespace store. It returns errAgentUnavailable when the store is none of
// the built-in SQL adapters or the server has no key wrapper or authorizer.
func newAgentService(cfg *settings, authz identity.Authorizer) (*agentsvc.Service, error) {
	if cfg.secretWrapper == nil || authz == nil {
		return nil, fmt.Errorf("%w: the server has no secret key wrapper or no authorizer", errAgentUnavailable)
	}

	// The two adapters return their own store structs, which share no Go
	// type, so one interface cannot name them both: each branch of the
	// switch hands the builder the ports of one adapter.
	switch store := cfg.namespaceStore.(type) {
	case *sqlite.Store:
		return buildAgentService(cfg, authz, agentPortSet{
			keys: store,
			items: func(sealer agent.SecretSealer) agent.SecretItems {
				return store.AgentSecretItems(sealer)
			},
			connection: func() agent.ConnectionStore { return store.AgentConnections() },
			allowlist:  func() agent.EgressAllowlistStore { return store.AgentEgressAllowlist() },
		})
	case *postgres.Store:
		return buildAgentService(cfg, authz, agentPortSet{
			keys: store,
			items: func(sealer agent.SecretSealer) agent.SecretItems {
				return store.AgentSecretItems(sealer)
			},
			connection: func() agent.ConnectionStore { return store.AgentConnections() },
			allowlist:  func() agent.EgressAllowlistStore { return store.AgentEgressAllowlist() },
		})
	default:
		return nil, fmt.Errorf("%w: the store is not a built-in SQL adapter", errAgentUnavailable)
	}
}

// errAgentUnavailable means that the server cannot offer the model connection.
// The agent routes stay unmounted.
var errAgentUnavailable = errors.New("the model connection is not available")

// agentPortSet is the ports of one built-in SQL adapter for the model
// connection.
type agentPortSet struct {
	keys       secret.InstallationKeyStore
	items      func(agent.SecretSealer) agent.SecretItems
	connection func() agent.ConnectionStore
	allowlist  func() agent.EgressAllowlistStore
}

// buildAgentService seals the secret items of one adapter with the
// installation keys and builds the service of the model connection.
func buildAgentService(
	cfg *settings, authz identity.Authorizer, ports agentPortSet,
) (*agentsvc.Service, error) {
	sealer, err := secret.NewInstallationSecrets(secret.InstallationConfig{
		Keys: ports.keys, Wrapper: cfg.secretWrapper, Now: cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("installation secrets: %w", err)
	}

	svc, err := agentsvc.New(agentsvc.Config{
		Secrets:    ports.items(sealer),
		Connection: ports.connection(),
		Allowlist:  ports.allowlist(),
		Authorizer: authz,
		Now:        cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("agent service: %w", err)
	}

	return svc, nil
}

type agentKeyStore interface {
	agent.HMACKeyStore
	secret.InstallationKeyStore
}

// ensureAgentKey checks the agent HMAC key, and makes it in production. It
// writes a log line for each start that ends without a usable key.
func (s *Server) ensureAgentKey(ctx context.Context) error {
	if s.agentKeys == nil {
		s.logger.InfoContext(ctx, "the store keeps no agent HMAC key, so operations that need the key are unavailable")
		return nil
	}
	secrets, err := secret.NewInstallationSecrets(
		secret.InstallationConfig{Keys: s.agentKeys, Wrapper: s.secretWrapper, Now: s.now},
	)
	if err != nil {
		return agent.ErrHMACKey
	}
	// A dev wrapper would prevent production from opening a fresh dev backup.
	if s.kind.kind == installation.KindProduction {
		err = agentsvc.EnsureHMACKey(ctx, s.agentKeys, secrets, s.now())
	} else {
		err = agentsvc.CheckHMACKey(ctx, s.agentKeys, secrets)
	}
	// Keep recovery endpoints available. Only startup can accept deferral.
	switch {
	case errors.Is(err, agent.ErrHMACKeyMissing):
		s.logger.InfoContext(
			ctx,
			"the dev server makes no agent HMAC key, so operations that need the key are unavailable",
		)
	case errors.Is(err, agent.ErrHMACKeyDeferred) && errors.Is(err, agent.ErrHMACKey):
		s.logger.ErrorContext(
			ctx,
			"the agent HMAC key is not usable, and a start after maintenance mode ends will stop",
			slog.String("error", err.Error()),
		)
	case errors.Is(err, agent.ErrHMACKeyDeferred):
		s.logger.WarnContext(ctx, "agent HMAC key creation waits for a restart after maintenance mode ends")
	default:
		return err
	}
	return nil
}

// Custom stores may omit the agent ports.
func (s *Server) bindAgentKeys(cfg *settings) {
	if keys, ok := cfg.namespaceStore.(agentKeyStore); ok {
		s.agentKeys = keys
	}
}
