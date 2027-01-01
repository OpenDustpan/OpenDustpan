package backup_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestDecodeRestoreSwapRefusesHostileResults checks that DecodeRestoreSwap
// returns ErrCorrupt, and a zero result, for a step result that
// EncodeRestoreSwap did not make.
func TestDecodeRestoreSwapRefusesHostileResults(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		result string
	}{
		{name: "negative expired update leases", result: `{"expiredUpdateLeases":-1}`},
		{name: "negative canceled jobs", result: `{"jobs":{"canceled":-1}}`},
		{name: "negative failed jobs", result: `{"jobs":{"failed":-1}}`},
		{name: "negative locked workspaces", result: `{"jobs":{"lockedWorkspaces":-1}}`},
		{name: "negative retired runners", result: `{"runners":{"retiredRunners":-1}}`},
		{name: "negative open join tokens", result: `{"runners":{"openJoinTokens":-1}}`},
		{name: "unknown count of runners", result: `{"runners":{"other":1}}`},
		{name: "unknown count of jobs", result: `{"jobs":{"other":1}}`},
		{name: "removed dropped temp admins count", result: `{"droppedTempAdmins":0,"expiredUpdateLeases":0}`},
		{name: "unknown field", result: `{"expiredUpdateLeases":1,"extra":1}`},
		{name: "unknown field only", result: `{"expiredLeases":3}`},
		{name: "text for a count", result: `{"expiredUpdateLeases":"1"}`},
		{name: "held unit with a line break", result: heldResult(`"ws-1\nws-2"`)},
		{name: "empty held unit", result: heldResult(`""`)},
		{name: "long held unit", result: heldResult(`"` + strings.Repeat("a", 129) + `"`)},
		{name: "too many held units", result: heldResult(strings.Repeat(`"ws-1",`, 501) + `"ws-1"`)},
		{name: "not an object", result: `[1,2]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := backup.DecodeRestoreSwap([]byte(tc.result))
			if !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("decode %s: error = %v, want ErrCorrupt", tc.result, err)
			}

			var none backup.KeepAccessResult
			if !reflect.DeepEqual(got, none) {
				t.Errorf("decode %s: result = %+v, want the zero result", tc.result, got)
			}
		})
	}
}

// TestRestoreSwapResultRoundTrips checks that the counts of a swap survive the
// step result.
func TestRestoreSwapResultRoundTrips(t *testing.T) {
	t.Parallel()

	want := backup.KeepAccessResult{
		ExpiredUpdateLeases: 2,
		HeldUnits:           []string{"stk-1", "ws-2"},
		Jobs:                backup.JobChanges{Canceled: 1, Failed: 2, LockedWorkspaces: 3},
		Runners: backup.RunnerChanges{
			RetiredRunners: 4, KeptRunnerKeys: 5, DrainingRunners: 6, EndedJoinTokens: 7, ActiveRunners: 8,
			OpenJoinTokens: 9,
		},
	}

	got, err := backup.DecodeRestoreSwap(backup.EncodeRestoreSwap(want, backup.PlainSwap(false)))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("decoded result = %+v, want %+v", got, want)
	}
}

// heldResult returns a step result that is right in each field other than the
// held units.
func heldResult(units string) string {
	kept := backup.KeepAccessResult{
		ExpiredUpdateLeases: 0, HeldUnits: []string{}, Runners: noRunnerChanges(),
		Jobs: backup.JobChanges{Canceled: 0, Failed: 0, LockedWorkspaces: 0},
	}
	result := string(backup.EncodeRestoreSwap(kept, backup.PlainSwap(false)))

	return strings.Replace(result, `"heldUnits":[]`, `"heldUnits":[`+units+`]`, 1)
}

// TestRestoreSwapResultTakesTheMostHeldUnits checks the limit of the held units,
// so that the refusals of the hostile cases come from the units alone.
func TestRestoreSwapResultTakesTheMostHeldUnits(t *testing.T) {
	t.Parallel()

	got, err := backup.DecodeRestoreSwap([]byte(heldResult(strings.Repeat(`"ws-1",`, 500) + `"ws-1"`)))
	if err != nil || len(got.HeldUnits) != backup.MaxHeldUnits+1 {
		t.Fatalf("decode = %d held units, %v; want %d", len(got.HeldUnits), err, backup.MaxHeldUnits+1)
	}
}
