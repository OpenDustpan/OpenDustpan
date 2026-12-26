package outputsharesvc_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

func TestCheckerDeniedReadFlood(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	f.rules.missing = true
	_, err := f.checker.CheckRead(t.Context(), &f.request)
	wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)
	for range 100 {
		_, err = f.checker.CheckRead(t.Context(), &f.request)
		if !errors.Is(err, outputsharesvc.ErrJobReadLimited) {
			t.Fatalf("denied job read over the limit = %v", err)
		}
	}
	if len(f.audit.entries) != 1 {
		t.Fatalf("wrote %d denials, want one", len(f.audit.entries))
	}

	// The first entry of the next window carries the count of the denials
	// that the limiter held back.
	f.clock.Add(2 * time.Minute)
	_, err = f.checker.CheckRead(t.Context(), &f.request)
	wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)
	if len(f.audit.entries) != 2 ||
		!strings.Contains(f.audit.entries[1].Reason, "; 100 further refusals since the last entry") {
		t.Fatalf("entries after the window: %+v", f.audit.entries)
	}

	f.rules.missing = false
	if _, err = f.checker.CheckRead(t.Context(), &f.request); err != nil {
		t.Fatalf("read after grant = %v", err)
	}
}

// TestCheckerFlushesTheCountOfAQuietJob floods with one job token, and lets
// the window end with no further denial of that token. The next denial of
// another job writes the count of the first token in its own entry.
func TestCheckerFlushesTheCountOfAQuietJob(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	f.rules.missing = true
	for i := range 31 {
		_, err := f.checker.CheckRead(t.Context(), &f.request)
		if err == nil || (i > 0 && !errors.Is(err, outputsharesvc.ErrJobReadLimited)) {
			t.Fatalf("denial %d = %v", i, err)
		}
	}
	if len(f.audit.entries) != 1 {
		t.Fatalf("wrote %d denials, want one", len(f.audit.entries))
	}

	f.clock.Add(2 * time.Minute)
	other := f.request
	other.Caller.JobID = "job-2"
	f.jobs.current.ID = "job-2"
	_, err := f.checker.CheckRead(t.Context(), &other)
	wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)

	var flushed int
	for i := range f.audit.entries {
		e := &f.audit.entries[i]
		if strings.Contains(e.Reason, `30 further refusals of "job-1" in the last window`) {
			flushed++
			if e.Namespace != "acme" || e.Validate() != nil {
				t.Fatalf("flush entry: %+v", e)
			}
		}
	}
	if flushed != 1 {
		t.Fatalf("flush entries = %d in %+v", flushed, f.audit.entries)
	}
}
