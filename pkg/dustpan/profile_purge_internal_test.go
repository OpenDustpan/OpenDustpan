package dustpan

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestJobScheduleProfileRetentionExpiryLists proves that a server that keeps
// profiles lists the schedule profile.retention-expiry every hour with a
// runner kind of one step, and that a server with no profiles lists neither.
func TestJobScheduleProfileRetentionExpiryLists(t *testing.T) {
	t.Parallel()

	srv := testServer(nil, "a")

	if specs := srv.profilePurgeSchedule(); len(specs) != 0 {
		t.Fatalf("schedules with no profiles = %+v, want none", specs)
	}

	if kinds := srv.profilePurgeKind(); len(kinds) != 0 {
		t.Fatalf("kinds with no profiles = %+v, want none", kinds)
	}

	srv.profilePurger = noProfilePurger()
	srv.profilePurger.profiles = &profile.Service{}

	wantProfileSchedule(t, srv)
}

// wantProfileSchedule checks that srv lists the schedule of the purge and its
// runner kind.
func wantProfileSchedule(t *testing.T, srv *Server) {
	t.Helper()

	var found *durable.ScheduleSpec

	for _, spec := range srv.jobSchedules() {
		if spec.Name == profile.RetentionExpiryName {
			found = &spec
		}
	}

	if found == nil || found.Kind != profile.KindRetentionExpiry || found.Interval != time.Hour ||
		found.Version != profile.RetentionExpiryVersion {
		t.Fatalf("schedules = %+v, want %s every hour", srv.jobSchedules(), profile.RetentionExpiryName)
	}

	var kind *durable.KindSpec

	for _, k := range srv.jobKinds() {
		if k.Kind == profile.KindRetentionExpiry {
			kind = &k
		}
	}

	if kind == nil || len(kind.Steps) != 1 || kind.Version != profile.RetentionExpiryVersion {
		t.Fatalf("kinds = %+v, want %s with one step", srv.jobKinds(), profile.KindRetentionExpiry)
	}
}

// TestProfilePurgeRunsAsItsHousekeepingPrincipal proves that the purge acts as
// the housekeeping principal of the purpose profile-purge.
func TestProfilePurgeRunsAsItsHousekeepingPrincipal(t *testing.T) {
	t.Parallel()

	p, err := housekeepingPrincipalOf(profilePurgePurpose)
	if err != nil || p.Subject != "housekeeping:profile-purge" || p.Kind != identity.KindService {
		t.Fatalf("principal = %+v, %v, want the service principal housekeeping:profile-purge", p, err)
	}

	if e := profilePurgeEntry(); e.PrincipalKind != audit.PrincipalKindService || e.Channel != audit.ChannelAPI {
		t.Errorf("entry template = %+v, want a service principal on the API channel", e)
	}
}
