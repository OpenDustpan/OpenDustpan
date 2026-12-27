package outputsharesvc_test

import (
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// TestDenialFloodIsLimited sends 100 denied direct reads in one window. The
// limiter writes one entry and keeps the count of the other 99. The first
// entry of the next window reports that count.
func TestDenialFloodIsLimited(t *testing.T) {
	t.Parallel()
	rig := encryptedReadRig(t)
	clock := &moveClock{mu: sync.Mutex{}, at: time.UnixMilli(1_790_000_000_000)}
	checker, err := outputsharesvc.NewChecker(outputsharesvc.CheckerConfig{
		JobReads: nil, Authorizer: rig.authz, States: rig.states, Namespaces: rig.ns, Audit: rig.audit,
		Logger: slog.New(slog.DiscardHandler), Now: clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		_, err = checker.CheckRead(t.Context(), new(personRequest(latestID, false)))
		wantDenial(t, err, outputshare.CheckClientEncrypted, outputshare.ErrClientEncrypted)
	}
	if len(rig.audit.entries) != 1 {
		t.Fatalf("wrote %d denials, want one", len(rig.audit.entries))
	}

	clock.Add(2 * time.Minute)
	_, err = checker.CheckRead(t.Context(), new(personRequest(latestID, false)))
	wantDenial(t, err, outputshare.CheckClientEncrypted, outputshare.ErrClientEncrypted)
	if len(rig.audit.entries) != 2 ||
		!strings.Contains(rig.audit.entries[1].Reason, "; 99 further refusals since the last entry") {
		t.Fatalf("entries after the window: %+v", rig.audit.entries)
	}
}

// TestDenialFloodFlushesAQuietKey floods with one person and lets the window
// end with no further denial of that person. The next denial of another
// person writes the count of the first one in a flush entry.
func TestDenialFloodFlushesAQuietKey(t *testing.T) {
	t.Parallel()
	rig := encryptedReadRig(t)
	clock := &moveClock{mu: sync.Mutex{}, at: time.UnixMilli(1_790_000_000_000)}
	checker, err := outputsharesvc.NewChecker(outputsharesvc.CheckerConfig{
		JobReads: nil, Authorizer: rig.authz, States: rig.states, Namespaces: rig.ns, Audit: rig.audit,
		Logger: slog.New(slog.DiscardHandler), Now: clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 12 {
		_, err = checker.CheckRead(t.Context(), new(personRequest(latestID, false)))
		wantDenial(t, err, outputshare.CheckClientEncrypted, outputshare.ErrClientEncrypted)
	}

	clock.Add(2 * time.Minute)
	other := personRequest(latestID, false)
	other.Caller.Subject = "bob"
	_, err = checker.CheckRead(t.Context(), &other)
	wantDenial(t, err, outputshare.CheckClientEncrypted, outputshare.ErrClientEncrypted)

	var flushed int
	for i := range rig.audit.entries {
		e := &rig.audit.entries[i]
		if strings.Contains(e.Reason, `11 further refusals of "alice" in the last window`) {
			flushed++
			if e.Namespace != "acme" || e.Validate() != nil {
				t.Fatalf("flush entry: %+v", e)
			}
		}
	}
	if flushed != 1 {
		t.Fatalf("flush entries = %d in %+v", flushed, rig.audit.entries)
	}
}
