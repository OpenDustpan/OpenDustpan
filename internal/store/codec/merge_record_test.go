package codec_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/audit"
)

// TestMergeRecordNamesItsBase proves that the audit entry of a merge names the base
// version, or says that there was no state, and never neither or both.
func TestMergeRecordNamesItsBase(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		base    string
		noState bool
		key     string
		value   string
	}{
		"a base":              {"sv-1", false, "baseVersionID", "sv-1"},
		"no state":            {"", true, "noState", "true"},
		"neither":             {"", false, "", ""},
		"a base and no state": {"sv-1", true, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			entry, err := codec.MergeRecord{
				Namespace:   "acme",
				WorkspaceID: "ws-1",
				Name:        "network",
				Version:     "sv-2",
				Parent:      "",
				Base:        tc.base,
				Claim:       "clm-1",
				Job:         "job-1",
				Holder:      "alice",
				At:          time.UnixMilli(1),
				NoState:     tc.noState,
			}.Entry()

			if tc.key == "" {
				if !errors.Is(err, audit.ErrInvalidEntry) {
					t.Fatalf("entry = %v, want ErrInvalidEntry", err)
				}

				return
			}

			if err != nil || entry.Changes[0].Key != tc.key || entry.Changes[0].New != tc.value {
				t.Fatalf("changes = %+v, %v; want %s = %s first", entry.Changes, err, tc.key, tc.value)
			}
		})
	}
}
