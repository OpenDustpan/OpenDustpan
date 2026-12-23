package jobstore

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestCloneJobCopiesTheProxyLogs proves that the end of the proxy logs of a
// cloned job does not change the job that a transaction read.
func TestCloneJobCopiesTheProxyLogs(t *testing.T) {
	t.Parallel()

	var (
		cur job.Job
		l   job.ProxyLog
		v   job.LogRef
	)

	v.ID, l.Session, l.Log = "jlv-1", "rps-1", &v
	cur.Phases = make([]job.Phase, 1)
	cur.Phases[0].ProxyLogs = []job.ProxyLog{l}

	next := cloneJob(&cur)
	if job.EndProxyLogs(&next, 0, time.Unix(1700000000, 0)) == nil {
		t.Fatal("EndProxyLogs ended no log")
	}

	if got := cur.Phases[0].ProxyLogs[0]; !got.EndedAt.IsZero() || !got.Log.ClosedAt.IsZero() {
		t.Fatalf("the end of the clone changed the job that was read: %+v, %+v", got, *got.Log)
	}
}
