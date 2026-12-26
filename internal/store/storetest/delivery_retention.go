package storetest

import (
	"testing"
	"time"
)

// DeliveryRetention runs the generated statement and checks the rows that remain.
type DeliveryRetention struct {
	Seed  func(query string, args ...any)
	Count func(query string, args ...any) int
	Prune func(now, written int64) (int64, error)
}

const (
	retentionDay = int64(24 * time.Hour / time.Millisecond)
	// RetentionNow is the publication time in milliseconds.
	RetentionNow = 50 * retentionDay
	retentionCut = RetentionNow - 30*retentionDay
)

// Check verifies the age, scope, order and publication bounds.
// Run the plan check on the first prune, with 10,000 jobs and few old rows.
func (f DeliveryRetention) Check(t *testing.T) {
	t.Helper()
	f.Seed(`INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
 VALUES ('acme','home',1,1,'ns-a'), ('other','home',1,1,'ns-b')`)
	f.Seed(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<10000)
 INSERT INTO follows_deliveries
 SELECT 'ns-a','jobs','src','v'||i,'target','user','started','','',0,'job'||i,'worker','',3,4,1,0,'',0,0 FROM seq`)
	f.Seed(`INSERT INTO triggers (namespace_id,id,unit_tool,unit_id,kind,preset,cron,source_namespace,
 source_tool,source_unit_id,paths,enabled,last_saver_subject,last_saver_id,created_at_ms,updated_at_ms)
 SELECT namespace_id,trigger_id,'pulumi','target','follows','','','acme','pulumi','src','',0,'principal','saver',1,1
 FROM (SELECT 'ns-a' AS namespace_id,'live' AS trigger_id UNION ALL SELECT 'ns-b','gone'
       UNION ALL SELECT 'ns-a','jobs' UNION ALL SELECT 'ns-a','waiting') AS t`)
	f.checkRows(t)
	f.checkBounds(t)
}

func (f DeliveryRetention) checkRows(t *testing.T) {
	t.Helper()
	const (
		here, other                = "ns-a", "ns-b"
		gone, live                 = "gone", "live"
		refused, expired, canceled = "refused", "expired", "canceled"
		jobs                       = 10000
	)
	type row struct {
		ns, trigger, version, outcome string
		published, ended              int64
		keep                          bool
	}
	// Only the other namespace has the deleted trigger. Its newer delivery
	// must not hide the latest publication in this namespace. A zero end
	// time and a pending row with an end time both stay. The uppercase version
	// is older than "b" in byte order, but not in the order of a language.
	rows := []row{
		{here, gone, "v1", refused, 9, retentionCut - 1, false},
		{other, gone, "v1", refused, 1, retentionCut - 1, true},
		{here, gone, "v2", canceled, 1, retentionCut, true},
		{here, gone, "v3", expired, 1, retentionCut + 1, true},
		{here, gone, "v4", deliveryPending, 1, 0, true},
		{here, gone, "v5", refused, 1, 0, true},
		{here, live, "z", canceled, 2, retentionCut - 1, false},
		{here, live, "a", deliverySuperseded, 3, 6, false},
		{here, live, "b", expired, 3, 5, true},
		{here, live, "C", expired, 3, 4, false},
		{other, live, "c", deliveryPending, 4, 0, true},
		{here, "jobs", "v0", expired, 1, 2, false},
		{other, "jobs", "v0", expired, 1, 2, true},
		{here, "waiting", "w1", refused, 1, 2, false},
		{here, "waiting", "w2", deliveryPending, 3, 0, true},
		{here, gone, "v6", deliveryPending, 1, 2, true},
	}
	var deleted int64
	for _, r := range rows {
		if !r.keep {
			deleted++
		}
		newer := ""
		if r.outcome == deliverySuperseded {
			newer = "b"
		}
		f.Seed(insertDelivery, r.ns, r.trigger, "src", r.version, "target", "user",
			r.outcome, "", "", 0, "", "", newer, r.published, r.ended, 0, 0, "", 0, 0)
	}
	f.Seed("ANALYZE follows_deliveries")
	f.wantPruned(t, 0, deleted)
	for _, r := range rows {
		n := f.Count(
			`SELECT count(*) FROM follows_deliveries WHERE namespace_id=$1 AND trigger_id=$2 AND version_id=$3`,
			r.ns,
			r.trigger,
			r.version,
		)
		if (n == 1) != r.keep {
			t.Errorf("%s/%s/%s count %d, want keep %t", r.ns, r.trigger, r.version, n, r.keep)
		}
	}
	if n := f.Count("SELECT count(*) FROM follows_deliveries WHERE outcome='started'"); n != jobs {
		t.Fatalf("kept %d jobs, want 10000", n)
	}
}

func (f DeliveryRetention) checkBounds(t *testing.T) {
	t.Helper()
	const (
		protected = 150
		batch     = 100
		large     = 120
		oldRows   = 225
		firstEnd  = 101
	)
	// Older protected rows must not consume the limit.
	f.Seed(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<150)
 INSERT INTO triggers (namespace_id,id,unit_tool,unit_id,kind,preset,cron,source_namespace,
 source_tool,source_unit_id,paths,enabled,last_saver_subject,last_saver_id,created_at_ms,updated_at_ms)
 SELECT 'ns-a','keep'||i,'pulumi','target','follows','','','acme','pulumi','src','',1,'principal','saver',1,1 FROM seq`)
	f.Seed(`INSERT INTO follows_deliveries
 SELECT namespace_id,id,'src','first','target','user','expired','','',0,'','','',1,2,1,0,'',0,0
 FROM triggers WHERE namespace_id='ns-a' AND id LIKE 'keep%'`)
	f.Seed(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<225)
 INSERT INTO follows_deliveries
 SELECT 'ns-a','removed','other','v'||i,'target','user','expired','','',0,'','','',1,100+i,1,0,'',0,0 FROM seq`)
	f.wantPruned(t, 1, batch)
	if n := f.Count("SELECT min(ended_at_ms) FROM follows_deliveries WHERE trigger_id='removed'"); n != firstEnd+batch {
		t.Fatalf("oldest end %d, want 201", n)
	}
	f.wantPruned(t, large, large)
	f.wantPruned(t, 0, oldRows-batch-large)
	if n := f.Count("SELECT count(*) FROM follows_deliveries WHERE trigger_id LIKE 'keep%'"); n != protected {
		t.Fatalf("kept %d newest rows, want 150", n)
	}
}

func (f DeliveryRetention) wantPruned(t *testing.T, written, want int64) {
	t.Helper()
	if n, err := f.Prune(RetentionNow, written); err != nil || n != want {
		t.Fatalf("prune with %d written = %d, %v, want %d", written, n, err, want)
	}
}
