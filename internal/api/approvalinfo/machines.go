// Package approvalinfo describes which named machines a requirement admits.
// It never authorizes a request.
package approvalinfo

// MachineEligibility is the answer for one requirement. It describes the rule, not
// current grants, token validity or approvals already spent on other gates.
type MachineEligibility struct {
	// MachinesAlone reports whether enough distinct named machines can fill all slots.
	MachinesAlone bool `json:"machinesAlone"`
	// Entries has one answer in the same position as each ID in machineIds.
	Entries []MachineEligibilityEntry `json:"entries"`
}

// MachineEligibilityEntry explains the effect of the requirement on one named principal.
type MachineEligibilityEntry struct {
	Eligible bool   `json:"eligible"`
	Reason   string `json:"reason"`
}

// Conditions holds the restrictions that apply to a machine. Only a job
// has a starter and can require a fresh step for a destroy.
type Conditions struct {
	HumansOnly  bool
	Window      bool
	StarterID   string
	DestroyStep bool
}

// Describe returns nil for a requirement that names no machines.
func (c Conditions) Describe(ids []string, count int) *MachineEligibility {
	if len(ids) == 0 {
		return nil
	}

	entries := make([]MachineEligibilityEntry, len(ids))
	eligible := make(map[string]struct{}, len(ids))
	for i, id := range ids {
		entries[i] = c.entry(id)
		if entries[i].Eligible {
			eligible[id] = struct{}{}
		}
	}

	return &MachineEligibility{MachinesAlone: count > 0 && len(eligible) >= count, Entries: entries}
}

func (c Conditions) entry(id string) MachineEligibilityEntry {
	switch {
	case id == "":
		return MachineEligibilityEntry{Eligible: false, Reason: "missing-id"}
	case c.HumansOnly:
		return MachineEligibilityEntry{Eligible: false, Reason: "humans-only"}
	case c.Window:
		return MachineEligibilityEntry{Eligible: false, Reason: "fresh-window"}
	case id == c.StarterID:
		return MachineEligibilityEntry{Eligible: false, Reason: "starter"}
	case c.DestroyStep:
		return MachineEligibilityEntry{Eligible: false, Reason: "destroy-step"}
	default:
		return MachineEligibilityEntry{Eligible: true, Reason: "named"}
	}
}
