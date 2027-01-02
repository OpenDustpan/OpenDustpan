package gate

import (
	"testing"
)

// TestEligibleCeiling checks the ceiling of distinct approvers that the
// evaluation counts for a requirement.
func TestEligibleCeiling(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		approvers Approvers
		want      int
		known     bool
	}{
		{"no approvers", Approvers{}, 0, true},
		{"NoApprover only", Approvers{Users: []string{NoApprover}}, 0, true},
		{"one user", Approvers{Users: []string{"alice"}}, 1, true},
		{"two users", Approvers{Users: []string{"alice", "bob"}}, 2, true},
		{"a repeated user counts once", Approvers{Users: []string{"alice", "alice"}}, 1, true},
		{"NoApprover and a user", Approvers{Users: []string{NoApprover, "alice"}}, 1, true},
		{"one machine", Approvers{MachineIDs: []string{"prn-m1"}}, 1, true},
		{"two machines", Approvers{MachineIDs: []string{"prn-m1", "prn-m2"}}, 2, true},
		{"humans only drops machines", Approvers{MachineIDs: []string{"prn-m1"}, HumansOnly: true}, 0, true},
		{"a user and a machine", Approvers{Users: []string{"alice"}, MachineIDs: []string{"prn-m1"}}, 2, true},
		{"a group is unknown", Approvers{Groups: []string{"sre"}}, 0, false},
		{"unit owners are unknown", Approvers{UnitOwners: true}, 0, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, known := tc.approvers.eligibleCeiling()
			if known != tc.known || got != tc.want {
				t.Errorf("eligibleCeiling() = %d, %v, want %d, %v", got, known, tc.want, tc.known)
			}
		})
	}
}
