package dustpan

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/tokenwarnsvc"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/notify"
)

var errWarningOwner = errors.New("token warning schedule: missing owner reader")

// The built-in stores supply all three ports. An embedder without a
// durable store or an outbox has no warning schedule.
func (out *assembleWorkersOut) configureTokenWarnings(
	cfg *settings, tokens *accesstoken.Service, namespaces tokenwarnsvc.NamespaceReader,
) error {
	outbox, ok := cfg.sinks.store.(notify.Outbox)
	if !ok || tokens == nil || cfg.durableStore == nil {
		return nil
	}

	owners, ok := cfg.namespaceStore.(tokenwarnsvc.OwnerReader)
	if !ok {
		return errWarningOwner
	}

	// The job has no default principal and no fallback: a server with no
	// authorizer records no warning, and says so.
	if cfg.authorizer == nil {
		cfg.logger.Warn("The server has no authorizer. The server records no token expiry warning.")

		return nil
	}

	runAs, err := housekeepingPrincipalOf("token-sweep")
	if err != nil {
		return fmt.Errorf("token warning schedule: %w", err)
	}

	entries, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		return fmt.Errorf("token warning schedule: %w", err)
	}

	svc, err := tokenwarnsvc.New(tokenwarnsvc.Config{
		Tokens:     tokens,
		Owners:     owners,
		Namespaces: namespaces,
		Outbox:     outbox,
		Principal:  runAs,
		Authorizer: cfg.authorizer,
		Audit:      entries,
		Now:        cfg.now,
		Logger:     cfg.logger,
	})
	if err != nil {
		return fmt.Errorf("token warning schedule: %w", err)
	}

	out.warnings = svc

	return nil
}

// Return failures to the durable runner. A retry uses the same dedupe keys.
func (s *Server) tokenWarningKind() durable.KindSpec {
	return durable.KindSpec{
		Kind: kindTokenWarning, Version: jobScheduleVersion, MinVersion: jobScheduleVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				_, err := s.tokenWarnings.Run(ctx)
				if err != nil {
					return nil, fmt.Errorf("run token warnings: %w", err)
				}

				return nil, nil
			}},
		},
	}
}
