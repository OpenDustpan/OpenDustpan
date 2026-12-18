package access_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/setting"
)

// countingSettings is a settings port that counts its reads and answers the
// reach setting as true.
type countingSettings struct {
	reads *atomic.Int32
}

func (c countingSettings) Effective(ctx context.Context, scope setting.Scope, key string) (setting.Item, error) {
	c.reads.Add(1)

	return access.FixedSettings(true).Effective(ctx, scope, key)
}

// TestServerDecisionReadsTheReachSettingOnce counts the reads of the reach
// setting of one decision on the installation, as a housekeeping sweep asks
// it: one read for the allowed decision and one for the denied decision. A
// second read would add round trips to each sweep.
func TestServerDecisionReadsTheReachSettingOnce(t *testing.T) {
	t.Parallel()

	reads := &atomic.Int32{}
	f := newFixtureWithSettings(t, nil, countingSettings{reads: reads})
	p := f.person(t, "sweeper")
	f.grant(t, prn("sweeper"), access.RoleInstallationOperator, identity.ServerObject())

	for _, action := range []identity.Action{identity.ActionServerReadAudit, identity.ActionServerSweepBlobs} {
		reads.Store(0)
		if err := f.authz.Authorize(t.Context(), p, action, identity.ServerObject()); err != nil &&
			!errors.Is(err, identity.ErrDenied) {
			t.Fatalf("authorize %s: %v", action, err)
		}

		if got := reads.Load(); got != 1 {
			t.Errorf("reads of the reach setting for %s = %d, want 1", action, got)
		}
	}
}
