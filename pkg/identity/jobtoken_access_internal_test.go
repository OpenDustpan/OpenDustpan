package identity

import "testing"

// TestNeverListWinsOverAPhase puts each action of the never list on the list of a
// phase by mistake. The never list still refuses it.
func TestNeverListWinsOverAPhase(t *testing.T) {
	t.Parallel()

	phase := append(JobTokenNeverActions(), ActionUnitRead)

	if !jobMayAsk(ActionUnitRead, phase) {
		t.Error("an action of the phase is refused")
	}

	for _, action := range JobTokenNeverActions() {
		if jobMayAsk(action, phase) {
			t.Errorf("the list of a phase gives %s, which is on the never list", action)
		}
	}

	if jobMayAsk(ActionUnitManage, phase) {
		t.Error("an action on no list is allowed")
	}
}
