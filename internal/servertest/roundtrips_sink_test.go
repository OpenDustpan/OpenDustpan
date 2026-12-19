package servertest_test

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/logsink/file"
)

func sinkProbeHarness(t *testing.T) (*rtHarness, *pgx.Conn) {
	t.Helper()
	api, err := dustpan.ParseComponents("api")
	if err != nil {
		t.Fatal(err)
	}
	sinks := make([]audit.ShipSink, 0, 3)
	for _, name := range []string{"east", "west", "central"} {
		sink, openErr := file.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
		if openErr != nil {
			t.Fatal(openErr)
		}
		t.Cleanup(func() {
			if closeErr := sink.Close(); closeErr != nil {
				t.Error(closeErr)
			}
		})
		sinks = append(sinks, audit.ShipSink{Sink: sink, Name: name, Kind: "file", Interval: time.Hour})
	}
	h := newRoundTripHarness(t, traceSinkProbe, dustpan.WithComponents(api), dustpan.WithAuditSinks(sinks...))
	conn, err := pgx.Connect(t.Context(), h.cluster.SchemaURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeTestConn(t, conn, "sink probe") })
	return h, conn
}

// The harness creates acme. The installation adds one scope.
func TestRoundTripsOfSinkProbe(t *testing.T) {
	t.Parallel()
	h, conn := sinkProbeHarness(t)
	small := measureSinkProbe(h, 2)
	tag, err := conn.Exec(t.Context(), `
 WITH added AS (
    INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
    SELECT 'scope-' || n, primary_installation, failover_version, created_at_ms, 'ns-scope-' || n
    FROM namespaces CROSS JOIN generate_series(1,998) AS n WHERE name='acme'
    RETURNING name
 ), delivered AS (
    INSERT INTO audit_sink_cursors (sink, namespace, sequence, updated_at_ms)
    SELECT 'east', name, 1, 0 FROM added
 )
 INSERT INTO audit_entries (namespace, sequence, subject, action, object, at_ms, channel, kind, outcome, hash)
 SELECT name, 1, 'subject', 'read', 'object', EXTRACT(EPOCH FROM CURRENT_TIMESTAMP)*1000, 'api', 'read', 'ok', 'hash'
 FROM added`)
	if err != nil || tag.RowsAffected() != 998 {
		t.Fatalf("seed scopes: %d, %v", tag.RowsAffected(), err)
	}
	large := measureSinkProbe(h, 1000)
	reportGrowth(t, "sink probe", small, large, nil)
}

func measureSinkProbe(h *rtHarness, scopes int) []roundTrip {
	h.t.Helper()
	h.measure(func() { checkSinkProbe(h, http.StatusOK) })
	trips := withoutPrepares(h.trips)
	counts := map[string]int{}
	for _, trip := range trips {
		counts[trip.sql]++
	}
	h.t.Logf("%d scopes: %v", scopes, counts)
	if counts["DatabaseNowMs"] != 1 || counts["ListAuditSinkPending"] != 3 {
		h.t.Fatalf("want one clock read and one batch per sink, got %v", counts)
	}
	checkCount(h.t, fmt.Sprintf("sink probe with %d scopes", scopes), trips, 1+3)
	return trips
}

func checkSinkProbe(h *rtHarness, want int) {
	h.t.Helper()
	status, body := h.send(http.MethodGet, h.cluster.URL(0)+"/health/ready/api", "", "")
	if status != want || (want == http.StatusServiceUnavailable && !strings.Contains(body, `"failed":["sink-lag"]`)) {
		h.t.Fatalf("sink probe status %d, want %d with the expected checks", status, want)
	}
	for _, detail := range []string{"central", "canary", "audit_sink_cursors", "SQLSTATE"} {
		if strings.Contains(body, detail) {
			h.t.Fatal("probe exposed sink or row details")
		}
	}
}

// Only the last sink needs the first entry. Its cursor in another scope
// must not hide that entry. A later sequence can have an earlier time.
func TestSinkProbeSharedCursors(t *testing.T) {
	t.Parallel()
	h, conn := sinkProbeHarness(t)
	_, err := conn.Exec(t.Context(), `
 INSERT INTO namespaces (name,primary_installation,failover_version,created_at_ms,id)
 VALUES ('canary','home',1,0,'ns-canary');
 INSERT INTO audit_entries (namespace,sequence,subject,action,object,at_ms,channel,kind,outcome,hash)
 VALUES ('canary',1,'subject','read','object',EXTRACT(EPOCH FROM CURRENT_TIMESTAMP)*1000,'api','read','ok','first'),
        ('canary',2,'subject','read','object',1,'api','read','ok','second'),
        ('orphan',1,'subject','read','object',1,'api','read','ok','orphan');
 INSERT INTO audit_sink_cursors (sink,namespace,sequence,updated_at_ms)
 VALUES ('east','canary',2,0),('west','canary',2,0),('central','acme',2,0)`)
	if err != nil {
		t.Fatal(err)
	}
	checkSinkProbe(h, http.StatusOK)
	_, err = conn.Exec(t.Context(), `INSERT INTO audit_sink_cursors (sink,namespace,sequence,updated_at_ms)
 VALUES ('central','canary',1,0)`)
	if err != nil {
		t.Fatal(err)
	}
	checkSinkProbe(h, http.StatusServiceUnavailable)
}

func TestSinkProbeFailedRead(t *testing.T) {
	t.Parallel()
	for name, query := range map[string]string{
		"invalid origin": `UPDATE audit_entries SET agent_run=E'canary\r\n' WHERE namespace='@server' AND sequence=1`,
		"missing cursor": `INSERT INTO namespaces (name,primary_installation,failover_version,created_at_ms,id)
        VALUES ('canary','home',1,0,'ns-canary');
        INSERT INTO audit_entries (namespace,sequence,subject,action,object,at_ms,channel,kind,outcome,hash)
        VALUES ('canary',1,'subject','read','object',1,'api','read','ok','canary');
        INSERT INTO audit_sink_cursors (sink,namespace,sequence,updated_at_ms)
        VALUES ('east','canary',1,0),('west','canary',1,0),('central','acme',1,0)`,
		"missing table": `ALTER TABLE audit_sink_cursors RENAME TO canary`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, conn := sinkProbeHarness(t)
			checkSinkProbe(h, http.StatusOK)
			if _, err := conn.Exec(t.Context(), query); err != nil {
				t.Fatal(err)
			}
			checkSinkProbe(h, http.StatusServiceUnavailable)
		})
	}
}
