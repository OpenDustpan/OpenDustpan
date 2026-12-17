package workspace_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/storefault"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestFinalizeRetryOnly checks the boundary before finalize. A failed
// attempt record returns to the client without a second write. The client
// can retry with the same capability and content, then replay the result.
func TestFinalizeRetryOnly(t *testing.T) {
	t.Parallel()

	const content = `{"version":4,"serial":1}`
	f := newCrashFixture(
		t,
		[]storefault.Fault{{Method: "RecordUploadAttempt", Call: 1, Kind: storefault.KindFail, Err: nil, Delay: 0}},
		nil,
	)
	ctx := t.Context()
	pending := f.beginCrash(t, newState("lineage-1", 1, content))
	upload := func() (workspace.StateVersion, error) {
		return f.service.Upload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(content))
	}

	if _, err := upload(); !errors.Is(err, namespace.ErrUnavailable) {
		t.Fatalf("first upload: %v, want ErrUnavailable", err)
	}
	f.checkUploadCalls(t, 1, 0)

	if _, err := f.service.Current(ctx, f.ws.ID); !errors.Is(err, workspace.ErrNoState) {
		t.Fatalf("current after failure: %v, want ErrNoState", err)
	}

	for _, step := range []string{"retry", "replay"} {
		got, err := upload()
		if err != nil || got.ID != pending.Version.ID {
			t.Fatalf("%s: version %s, error %v, want %s and no error", step, got.ID, err, pending.Version.ID)
		}
		f.checkUploadCalls(t, 2, 1)
	}

	current, err := f.service.Current(ctx, f.ws.ID)
	if err != nil || current.ID != pending.Version.ID {
		t.Fatalf(
			"current after replay: version %s, error %v, want %s and no error",
			current.ID,
			err,
			pending.Version.ID,
		)
	}
	if got := readCrashContent(t, f.service, current); got != content {
		t.Fatalf("current content = %q, want %q", got, content)
	}
}

func (f *crashFixture) checkUploadCalls(t *testing.T, attempts, finalizes int) {
	t.Helper()
	if n := f.sql.Calls("RecordUploadAttempt"); n != attempts {
		t.Fatalf("RecordUploadAttempt calls = %d, want %d", n, attempts)
	}
	if n := f.sql.Calls("FinalizeStateVersion"); n != finalizes {
		t.Fatalf("FinalizeStateVersion calls = %d, want %d", n, finalizes)
	}
}
