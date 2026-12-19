package dustpan

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// tempAdminSweep runs the scheduled expiry of temporary administrators as
// the housekeeping principal of the expiry, with the authorizer chain of the
// server and the audit store of the installation.
type tempAdminSweep struct {
	svc       *tempadmin.Service
	principal identity.Principal
	authz     identity.Authorizer
	entries   audit.ServerStore
	// err holds the reason that the sweep cannot run: each run fails with it.
	err error
}

// tempAdminSweepOf returns the scheduled expiry over svc, or nil when svc is
// nil. A missing principal or audit store makes each run fail: no scheduled
// expiry runs as the server.
func tempAdminSweepOf(cfg *settings, svc *tempadmin.Service) *tempAdminSweep {
	if svc == nil {
		return nil
	}

	var noPrincipal identity.Principal

	sweep := &tempAdminSweep{svc: svc, principal: noPrincipal, authz: cfg.authorizer, entries: nil, err: nil}

	sweep.principal, sweep.err = housekeepingPrincipalOf("temp-admin-expiry")
	if sweep.err != nil {
		return sweep
	}

	sweep.entries, sweep.err = serverAuditOf(cfg.namespaceStore)

	return sweep
}

// run ends the temporary administrators whose fixed time ended, once.
func (t *tempAdminSweep) run(ctx context.Context) ([]string, error) {
	if t.err != nil {
		return nil, fmt.Errorf("temporary administrator expiry: %w", t.err)
	}

	done, err := t.svc.SweepScheduled(ctx, t.principal, t.authz, t.entries)
	if err != nil {
		return done, fmt.Errorf("temporary administrator expiry: %w", err)
	}

	return done, nil
}
