package profiletest_test

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestOpenForJobStopsAtItsTimeLimit opens the profiles of a job on a slow store that
// ignores the context. The refusal has one entry.
func TestOpenForJobStopsAtItsTimeLimit(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]struct {
		each time.Duration
		want error
	}{
		"above the limit": {10 * time.Second, profile.ErrLimit},
		"below the limit": {time.Second, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				fx := newJobFixture(t)
				names := make([]string, 0, 10)

				for i := range 10 {
					names = append(names, fmt.Sprintf("p%d", i))
					createOpenProfile(t, fx.openFixture, names[i], "schemaVersion: 1\nvalues: {a: 1}\n")
				}

				fx.save(t, "root", importsDoc(names...))
				in := fx.start(t)

				var spent atomic.Int64

				fx.svc = rebuildOpenService(t, fx.openFixture, func(cfg *profile.Config) {
					cfg.Store = slowStore{Store: cfg.Store, each: row.each, spent: &spent}
				}, profile.WithJobs(fx.world, fx.world.LivePrincipal))

				if row.want != nil {
					fx.checkRefusal(t, in, row.want, "limit", audit.OutcomeFailure)
				} else if _, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), in); err != nil {
					t.Fatal(err)
				}

				if took := time.Duration(spent.Load()); took > profile.MaxOpenTime+3*row.each {
					t.Errorf("the open took %s, want at most %s", took, profile.MaxOpenTime)
				}
			})
		})
	}
}

// TestOpenForJobLimitsItsPaths opens pins whose profiles have more paths than one job may
// store. The pins of a running job come from a stored row, so the start does not
// protect the open.
func TestOpenForJobLimitsItsPaths(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	names := saveLeaves(t, fx, 32, strings.Repeat("x", 490))

	// Each attachment alone is within the limits, so each start gives a pin.
	var in profile.JobOpen

	for _, half := range [][]string{names[:16], names[16:]} {
		root := "root-" + half[0]
		createOpenProfile(t, fx.openFixture, root, "schemaVersion: 1\n"+importsDoc(half...))
		fx.attach(t, root, "latest")

		all := fx.world.covers
		fx.world.covers = all[len(all)-1:]
		one := fx.start(t)
		fx.world.covers = all

		one.Profiles = append(in.Profiles, one.Profiles...)
		in = one
	}

	_, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), in)
	if !errors.Is(err, profile.ErrLimit) || !strings.Contains(err.Error(), "the paths of the profiles") {
		t.Errorf("OpenForJob = %v, want ErrLimit for the paths", err)
	}

	if entries := fx.opens(t); len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied {
		t.Errorf("entries = %+v, want one denial", entries)
	}
}
