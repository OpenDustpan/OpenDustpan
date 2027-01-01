package backup_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/profile"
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
		{name: "negative waiting deliveries", result: `{"notifications":{"waitingDeliveries":-1}}`},
		{name: "negative unrouted notifications", result: `{"notifications":{"unroutedNotifications":-1}}`},
		{name: "negative kept retractions", result: `{"retractions":{"kept":-1}}`},
		{name: "negative refused tags", result: `{"retractions":{"refusedTags":-1}}`},
		{name: "negative revision", result: `{"retractions":{"revisions":[{"revision":-1}]}}`},
		{name: "negative revision before", result: `{"retractions":{"revisions":[{"revisionBefore":-1}]}}`},
		{
			name:   "too many tags of a revision",
			result: `{"retractions":{"revisions":[{"tags":["a"` + strings.Repeat(`,"a"`, profile.MaxTags) + `]}]}}`,
		},
		{name: "a profile name with a line break", result: `{"retractions":{"revisions":[{"profileName":"a\nb"}]}}`},
		{name: "a tag with a hidden character", result: `{"retractions":{"revisions":[{"tags":["a\u202eb"]}]}}`},
		{
			name:   "a long namespace name",
			result: `{"retractions":{"revisions":[{"namespace":"` + strings.Repeat("a", 257) + `"}]}}`,
		},
		{
			name:   "too many revisions",
			result: `{"retractions":{"revisions":[{}` + strings.Repeat(`,{}`, backup.MaxReportedRetractions) + `]}}`,
		},
		{name: "unknown field", result: `{"expiredUpdateLeases":1,"extra":1}`},
		{name: "unknown field only", result: `{"expiredLeases":3}`},
		{name: "negative count of purged units", result: `{"shreds":{"purgedUnits":-1}}`},
		{name: "negative count of redacted items", result: `{"shreds":{"redactedItems":-1}}`},
		{name: "negative count of stopped records", result: `{"shreds":{"stoppedRecords":-1}}`},
		{name: "negative count of ended issuer keys", result: `{"issuerKeys":{"endedKeys":-1}}`},
		{name: "negative count of kept issuer keys", result: `{"issuerKeys":{"keptKeys":-1}}`},
		{name: "negative count of namespaces with new keys", result: `{"issuerKeys":{"newKeyNamespaces":-1}}`},
		{name: "negative count of active issuer keys", result: `{"issuerKeys":{"activeKeys":-1}}`},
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
		Shreds:        backup.ShredChanges{PurgedUnits: 3, RedactedItems: 4, StoppedRecords: 5},
		IssuerKeys:    backup.IssuerKeyChanges{EndedKeys: 6, KeptKeys: 7, NewKeyNamespaces: 8, ActiveKeys: 9},
		Notifications: backup.EndedNotifications{WaitingDeliveries: 3, UnroutedNotifications: 4},
		Retractions: backup.RetractionChanges{
			Kept: 1, ChangedReplacements: 1, RefusedTags: 1, OtherDocuments: 0,
			Revisions: []backup.RetractionChange{retractedRevision()},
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

// retractedRevision returns the record of a revision that a swap left retracted.
func retractedRevision() backup.RetractionChange {
	return backup.RetractionChange{
		Namespace: "acme", ProfileID: "prf-a1", Profile: "team/app", Revision: 2, RevisionBefore: 4,
		Retracted: true, Newest: true,
		Replacement: 1, ReplacementChanged: true, ReplacementBefore: 3, Tags: []string{"stable"},
	}
}

// heldResult returns a step result that is right in each field other than the
// held units.
func heldResult(units string) string {
	kept := backup.KeepAccessResult{
		ExpiredUpdateLeases: 0, HeldUnits: []string{}, Runners: noRunnerChanges(),
		Shreds: noShredChanges(), IssuerKeys: noIssuerKeyChanges(), Notifications: noNotifications(),
		Retractions: noRetractions(), Jobs: backup.JobChanges{Canceled: 0, Failed: 0, LockedWorkspaces: 0},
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
