package devstrip

import (
	"encoding/json"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
)

func TestStripKeepsHumansOnly(t *testing.T) {
	t.Parallel()

	const body = `{"approvers":{"users":["dev:admin","alice"],"userIds":["d","a"],"machineIds":["prn-bot"],"humansOnly":true}}`
	got, err := stripBody(body)
	if err != nil {
		t.Fatal(err)
	}

	var doc struct {
		Approvers gate.Approvers `json:"approvers"`
	}
	if err := json.Unmarshal([]byte(got.body), &doc); err != nil {
		t.Fatal(err)
	}

	a := doc.Approvers
	if !a.HumansOnly || len(a.MachineIDs) != 1 || a.MachineIDs[0] != "prn-bot" ||
		len(a.Users) != 1 || a.Users[0] != "alice" || len(a.UserIDs) != 1 || a.UserIDs[0] != "a" {
		t.Fatalf("stripped approvers = %+v, want alice and the machine ID with humans only", a)
	}
}
