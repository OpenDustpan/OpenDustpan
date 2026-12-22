package job

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/jobproxy"
)

// TestAppendProxyRecordsStopsBeforeTheStore checks the guards of the recorder
// alone: a batch number out of range reads no job, and a session with no open
// proxy log reserves no chunk. The store refuses both too, so its fakes count
// the calls that must not come.
//
// Guards under test: the check of Seq and the check of the open proxy log in
// AppendProxyRecords.
func TestAppendProxyRecordsStopsBeforeTheStore(t *testing.T) {
	t.Parallel()

	batch, err := jobproxy.NewRecordBatch([]jobproxy.Record{{
		ID: 1, Part: jobproxy.PartStart, Time: time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC),
		Operation: jobproxy.OperationPlan, Mode: jobproxy.ModeInspect, Method: "GET", Host: "api.example.com",
		Path: "/v1", Rule: "r", Reason: jobproxy.RecordReasonNone, Status: 0, Bytes: 0,
	}})
	if err != nil {
		t.Fatal(err)
	}

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, time.December, 21, 11, 0, 0, 0, time.UTC)

	// The literals name no field on purpose: this test needs only the open and
	// the ended proxy log.
	var ended ProxyLog
	ended.Session, ended.EndedAt = "rps-1", at

	for name, tt := range map[string]struct {
		logs  []ProxyLog
		seq   int
		reads int
	}{
		"a negative number":      {nil, -1, 0},
		"a number above the end": {nil, MaxLogChunks, 0},
		"no proxy log":           {nil, 0, 1},
		"an ended proxy log":     {[]ProxyLog{ended}, 0, 1},
	} {
		var j Job

		j.ID, j.Spec.Unit, j.Phases = "job-1", unit, make([]Phase, 1)
		j.Phases[0].Kind, j.Phases[0].ProxyLogs = PhasePlan, tt.logs

		jobs := &chunkJobs{Store: nil, job: j, err: nil, reads: 0}
		store := &chunkReserves{RecordStore: nil, reserves: 0}
		r := &DurableRecorder{
			store:       store,
			jobs:        jobs,
			blobs:       nil,
			sealer:      nil,
			namespaces:  nil,
			applyGate:   nil,
			denialAudit: nil,
			retention: history.RetentionSettings{
				Plan:   0,
				JobLog: 0,
			},
			now: func() time.Time { return at },
			log: slog.New(slog.DiscardHandler),
		}

		var c PhaseClaim

		c.Job, c.Fence.Namespace = "job-1", "acme"

		err = r.AppendProxyRecords(t.Context(), c, ProxyAppend{
			Session: "rps-1", Seq: tt.seq, Batch: batch, MaxChunks: 1, MaxBytes: 1 << 20,
		})
		if !errors.Is(err, ErrInvalid) || strings.Contains(fmt.Sprint(err), "api.example.com") {
			t.Errorf("%s: %v, want ErrInvalid with no host", name, err)
		}

		if jobs.reads != tt.reads || store.reserves != 0 {
			t.Errorf("%s: %d job reads and %d reserves, want %d and 0", name, jobs.reads, store.reserves, tt.reads)
		}
	}
}
