package limitgroups

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestLiftsRefusesARename proves the rule of lifts on its own: a rename moves
// no member, so it lifts nothing, also for a group that both changes of its
// members can lift. LimitLiftedBy answers a rename before it calls lifts; this
// test does not rely on that answer.
func TestLiftsRefusesARename(t *testing.T) {
	t.Parallel()

	both := cedargo.GroupDirections{Add: true, Remove: true}

	if lifts(both, principal.GroupChangeRename) {
		t.Fatal("lifts(rename) = true, want false: a rename moves no member")
	}

	if !lifts(both, principal.GroupChangeAddMember) || !lifts(both, principal.GroupChangeRemoveMember) {
		t.Fatal("lifts of an add or a remove = false, want true for a group that both changes can lift")
	}

	if !lifts(both, principal.GroupChange(99)) {
		t.Fatal("lifts of an unknown change = false, want true: an unknown change fails closed")
	}
}
