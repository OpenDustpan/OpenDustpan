package dustpan

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/tempadminwarnsvc"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// configureLastAdminWarnings builds the job that warns before a temporary
// administrator expires as the last site administrator. The built-in stores
// supply all its ports. An embedder without a durable store, an outbox or the
// records has no warning schedule, and the server log says so.
func (out *assembleWorkersOut) configureLastAdminWarnings(cfg *settings) error {
	outbox, ok := cfg.sinks.store.(notify.Outbox)
	if !ok || cfg.durableStore == nil {
		cfg.logger.Warn("The server has no durable store or no outbox. " +
			"The server records no warning about the last site administrator.")

		return nil
	}

	records, ok := cfg.namespaceStore.(tempadmin.LastAdministratorReader)
	if !ok {
		cfg.logger.Warn("The store does not list the expiry of temporary administrators. " +
			"The server records no warning about the last site administrator.")

		return nil
	}

	// The job has no default principal and no fallback: a server with no
	// authorizer records no warning, and says so.
	if cfg.authorizer == nil {
		cfg.logger.Warn(
			"The server has no authorizer. The server records no warning about the last site administrator.",
		)

		return nil
	}

	runAs, err := housekeepingPrincipalOf("temp-admin-expiry")
	if err != nil {
		return fmt.Errorf("temporary administrator warning schedule: %w", err)
	}

	entries, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		return fmt.Errorf("temporary administrator warning schedule: %w", err)
	}

	svc, err := tempadminwarnsvc.New(tempadminwarnsvc.Config{
		Records: records, Outbox: outbox, Principal: runAs, Authorizer: cfg.authorizer,
		Audit: entries, Now: cfg.now, Logger: cfg.logger,
	})
	if err != nil {
		return fmt.Errorf("temporary administrator warning schedule: %w", err)
	}

	out.adminWarnings = svc

	return nil
}

// lastAdminWarningKind returns the runner kind of the warning job. A failure
// goes to the durable runner and gets no retry: the next tick of the schedule
// checks again. So one tick writes at most one audit entry for each person.
func (s *Server) lastAdminWarningKind() durable.KindSpec {
	return durable.KindSpec{
		Kind: kindLastAdminWarning, Version: jobScheduleVersion, MinVersion: jobScheduleVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				if _, err := s.lastAdminWarnings.Run(ctx); err != nil {
					return nil, durable.Permanent(fmt.Errorf("run temporary administrator warnings: %w", err))
				}

				return nil, nil
			}},
		},
		EndStuck: nil,
	}
}
