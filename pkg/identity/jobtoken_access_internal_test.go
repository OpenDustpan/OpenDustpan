package identity

import "testing"

// TestNeverListWinsOverAPhase puts an access action on the list of a phase by
// mistake. The never list still refuses it.
func TestNeverListWinsOverAPhase(t *testing.T) {
	t.Parallel()

	phase, never := []Action{ActionUnitRead, ActionUnitManageAccess}, []Action{ActionUnitManageAccess}

	if !jobMayAsk(ActionUnitRead, phase, never) {
		t.Error("an action of the phase is refused")
	}

	if jobMayAsk(ActionUnitManageAccess, phase, never) {
		t.Error("the list of a phase gives an action of the never list")
	}

	if jobMayAsk(ActionUnitManage, phase, never) {
		t.Error("an action on no list is allowed")
	}
}
