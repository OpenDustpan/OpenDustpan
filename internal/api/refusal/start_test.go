package refusal_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestRecordStartKeepsOneEntryForEachCause proves that a caller who repeats the
// refusals of the Git host and of the limit writes one entry for each cause in a
// window, that no cause hides a denial, and that the next window has the count.
func TestRecordStartKeepsOneEntryForEachCause(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, denylimit.New(denylimit.Config{
		Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: func() time.Time { return now },
	}), &failures)

	unit, err := identity.UnitObject("opentofu", "team", "web")
	if err != nil {
		t.Fatal(err)
	}

	limited := &job.SourceLimitError{After: time.Minute}

	for range 5 {
		for _, refused := range []error{
			&job.RefNotFoundError{Repository: "hunter2", Ref: "hunter2"},
			&job.SourceUnavailableError{After: 0}, limited, identity.ErrDenied,
		} {
			recordStart(t, rec, unit, refused)
		}
	}

	if len(store.entries) != 4 || strings.Contains(fmt.Sprintf("%+v", store.entries), "hunter2") {
		t.Fatalf("the entries = %+v, want one for each cause and no text of the caller", store.entries)
	}

	now = now.Add(time.Minute)

	recordStart(t, rec, unit, limited)

	counted := 0

	for i := range store.entries {
		if r := store.entries[i].Reason; strings.HasPrefix(r, "too many starts asked the Git host") &&
			strings.Contains(r, "; 4 further refusals") {
			counted++
		}
	}

	if counted != 1 {
		t.Errorf("the entries = %+v, want one limit entry with the count 4", store.entries)
	}
}

// recordStart records the refusal err of a start of a plan, as a route does.
func recordStart(t *testing.T, rec *refusal.Recorder, unit identity.Object, err error) {
	t.Helper()

	denial, ok := refusal.Start(err, identity.ActionUnitRunPlan, unit.WithUnitID("unt-web"), "")
	if !ok {
		t.Fatalf("Start(%v) gives no entry", err)
	}

	rec.RecordStart(request(t, "/api/x"), person("bo"), denial)
}
