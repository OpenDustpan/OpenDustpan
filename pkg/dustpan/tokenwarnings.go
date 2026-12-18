package dustpan

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/tokenwarnsvc"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/notify"
)

// The built-in stores supply all three ports. An embedder without a
// durable store or an outbox has no warning schedule.
func (s *Server) configureTokenWarnings(cfg *settings) error {
	outbox, ok := cfg.sinks.store.(notify.Outbox)
	if !ok || s.tokens == nil || cfg.durableStore == nil {
		return nil
	}

	owners, _ := cfg.namespaceStore.(tokenwarnsvc.OwnerReader)
	svc, err := tokenwarnsvc.New(tokenwarnsvc.Config{
		Tokens: s.tokens, Owners: owners, Outbox: outbox, Now: cfg.now, Logger: cfg.logger,
	})
	if err != nil {
		return fmt.Errorf("token warning schedule: %w", err)
	}

	s.tokenWarnings = svc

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
