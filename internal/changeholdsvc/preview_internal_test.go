package changeholdsvc

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
)

func TestPreviewMasksOpaqueOpeningOnly(t *testing.T) {
	t.Parallel()
	rows := []ReleaseOpening{{Job: "job-a", Reason: "future-code", OpenedAt: time.Unix(1, 0)}}
	out, err := checkedOpenings(rows)
	if err != nil || len(out) != 1 || out[0].Reason != "unknown" || out[0].Reason.Valid() ||
		rows[0].Reason != "future-code" {
		t.Fatalf("preview %#v, input %#v, error %v", out, rows, err)
	}
	for _, code := range []changehold.OpenCode{"", "bad\ncode"} {
		bad := rows[0]
		bad.Reason = code
		if got, err := checkedOpenings(append(rows, bad)); got != nil || !errors.Is(err, changehold.ErrInvalid) {
			t.Fatalf("unsafe preview %#v, error %v", got, err)
		}
	}
}
