//go:build e2e

//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package e2e_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// jobProxyRecordsDocsPage is the guide whose commands TestJobProxyRecords runs.
const jobProxyRecordsDocsPage = "docs/guides/job-proxy-records.md"

// proxyRecordsPage is the answer of the read route.
type proxyRecordsPage struct {
	Proxied     bool               `json:"proxied"`
	RulesDigest string             `json:"rulesDigest"`
	Allowed     int                `json:"allowed"`
	Refused     int                `json:"refused"`
	Last        int                `json:"last"`
	More        bool               `json:"more"`
	Records     []proxyRecordsItem `json:"records"`
	// Completeness says if records are missing.
	Completeness proxyCompleteness `json:"completeness"`
}

// proxyCompleteness is the completeness of the records of a phase.
type proxyCompleteness struct {
	State   string `json:"state"`
	Missing int64  `json:"missing"`
}

// proxyRecordsItem is one request of the answer.
type proxyRecordsItem struct {
	Seq     int    `json:"seq"`
	Host    string `json:"host"`
	Path    string `json:"path"`
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"`
	Status  int    `json:"status"`
	End     string `json:"end"`
}

// TestJobProxyRecords sends the records of a job proxy with the sender of the
// launcher to the real server binary, ends the phase, and reads the records with
// the commands of the guide: an allowed request, a refused one, and one that began
// just before the end of the phase, whose end comes after it. The audit log has one entry with the counts.
func TestJobProxyRecords(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)

			jobProxyRecordsPageText(t)
			readsJobProxyRecords(t, env, recordsAProxiedPhase(t, env))
		})
	}
}

// jobProxyRecord returns one part of the record of a request.
func jobProxyRecord(id int64, part proxyrecord.RecordPart, host string, status int) proxyrecord.Record {
	reason := proxyrecord.RecordReasonNone
	if part == proxyrecord.PartRefused {
		reason = proxyrecord.RecordReason(proxy.ReasonNoRuleHost)
	}

	return proxyrecord.Record{
		ID:        id,
		Part:      part,
		Time:      time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC),
		Operation: proxyrecord.Operation(jobproxy.OperationPlan),
		Mode:      proxyrecord.Mode(jobproxy.ModeInspect),
		Method:    http.MethodGet,
		Host:      host,
		Path:      "/v1/items",
		Rule:      "",
		Reason:    reason,
		Status:    status,
		Bytes:     0,
	}
}

// recordsAProxiedPhase runs a phase with a job proxy and returns its job.
func recordsAProxiedPhase(t *testing.T, env *e2e.Env) string {
	t.Helper()

	ctx := t.Context()
	c := claimAPhase(t, env)
	// With no proxy rule the server opens no log for the records.
	saveNamespaceProxyRule(t, env)

	handoff := c.runner.ProxyHandoff(ctx, t, c.operation)
	launcher := env.OpenSession(ctx, t, c.handoff)

	opened, status, body := env.OpenProxySession(ctx, t, handoff)
	if status != http.StatusOK || opened == nil {
		t.Fatalf("open the proxy session = %d %s, want 200", status, body)
	}

	wantWrongKind(t, "a launcher session sends records", func() (int, []byte) {
		return launcher.Post(ctx, t, strings.Replace(protocol.PathProxyRecords, "{seq}", "0", 1), nil)
	})

	sender := opened.Records()

	for seq, batch := range [][]proxyrecord.Record{
		{
			jobProxyRecord(1, proxyrecord.PartStart, "api.example.com", 0),
			jobProxyRecord(2, proxyrecord.PartRefused, "other.example.com", http.StatusForbidden),
		},
		{
			jobProxyRecord(1, proxyrecord.PartEnd, "api.example.com", http.StatusOK),
			jobProxyRecord(3, proxyrecord.PartStart, "last.example.com", 0),
		},
	} {
		if err := sender.SendRecords(ctx, seq, batch); err != nil {
			t.Fatalf("send batch %d: %v", seq, err)
		}
	}

	wantNoContent(t, "finish the phase", func() (int, []byte) {
		return launcher.Post(
			ctx,
			t,
			protocol.PathSessionFinish,
			protocol.Finish{Succeeded: false, Message: "stop", ResourcesLeft: nil, LeaseLost: false},
		)
	})

	// The last records come after the end of the phase, and then the end mark.
	late := []proxyrecord.Record{jobProxyRecord(3, proxyrecord.PartEnd, "last.example.com", http.StatusOK)}
	if err := sender.SendRecords(ctx, 2, late); err != nil {
		t.Fatalf("send a batch after the end of the phase: %v", err)
	}

	if err := sender.EndRecords(ctx, 3, 0); err != nil {
		t.Fatalf("send the end mark: %v", err)
	}

	if err := sender.SendRecords(ctx, 3, late); !errors.Is(err, proxy.ErrRecordsEnded) &&
		!errors.Is(err, proxy.ErrRecordsRefused) {
		t.Fatalf("send a batch after the end mark = %v, want a refusal", err)
	}

	return c.job
}

// readsJobProxyRecords reads the records of job in two pages, and the audit entry
// of its phase.
func readsJobProxyRecords(t *testing.T, env *e2e.Env, job string) {
	t.Helper()

	path := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/jobs/" + job + "/proxy-records?phase=plan"

	first := jobProxyRecordsPage(t, env, path+"&limit=2")
	if !strings.HasPrefix(first.RulesDigest, "sha256:") {
		t.Errorf("digest of the rules = %q, want a SHA-256 digest", first.RulesDigest)
	}

	if first.Completeness.State != "complete" || first.Completeness.Missing != 0 {
		t.Errorf("completeness = %+v, want complete with 0 missing", first.Completeness)
	}

	wantProxyRecords(t, first, proxyRecordsPage{
		Completeness: first.Completeness,
		Proxied:      true, RulesDigest: first.RulesDigest, Allowed: 2, Refused: 1, Last: 2, More: true,
		Records: []proxyRecordsItem{
			{
				Seq: 1, Host: "api.example.com", Path: "/v1/items", Allowed: true, Reason: "",
				Status: http.StatusOK, End: "recorded",
			},
			{
				Seq: 2, Host: "other.example.com", Path: "/v1/items", Allowed: false,
				Reason: string(proxy.ReasonNoRuleHost), Status: http.StatusForbidden, End: "recorded",
			},
		},
	})

	// The request began just before the end of the phase, and its end came later.
	wantProxyRecords(t, jobProxyRecordsPage(t, env, path+"&after=2"), proxyRecordsPage{
		Completeness: first.Completeness,
		Proxied:      true, RulesDigest: first.RulesDigest, Allowed: 2, Refused: 1, Last: 3, More: false,
		Records: []proxyRecordsItem{{
			Seq: 3, Host: "last.example.com", Path: "/v1/items", Allowed: true, Reason: "",
			Status: http.StatusOK, End: "recorded",
		}},
	})

	status, body, err := env.APIStatus(
		t.Context(),
		http.MethodGet,
		"/api/audit/entries?organization="+e2e.Namespace,
		"",
	)
	if err != nil || status != http.StatusOK || strings.Count(body, "proxy-phase-ended") != 1 {
		t.Errorf("audit entries = %d, %v with %d entries for the phase, want 1", status, err,
			strings.Count(body, "proxy-phase-ended"))
	}

	if late := strings.Count(body, "proxy-records-late"); late != 2 {
		t.Errorf("audit entries of late records = %d, want 2: the batch and the mark", late)
	}
}

// wantProxyRecords fails unless got is want.
func wantProxyRecords(t *testing.T, got, want proxyRecordsPage) {
	t.Helper()

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("page of records = %+v, want %+v", got, want)
	}
}

// jobProxyRecordsPage reads one page.
func jobProxyRecordsPage(t *testing.T, env *e2e.Env, path string) proxyRecordsPage {
	t.Helper()

	status, body, err := env.ServerAPIStatus(t.Context(), http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET %s = %d, %v: %s", path, status, err, body)
	}

	var page proxyRecordsPage
	if err = json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}

	return page
}

// jobProxyRecordsPageText fails unless the guide holds the commands that the test
// runs.
func jobProxyRecordsPageText(t *testing.T) {
	t.Helper()

	root, err := os.OpenRoot("..")
	if err != nil {
		t.Fatalf("open the repository: %v", err)
	}

	data, readErr := root.ReadFile(jobProxyRecordsDocsPage)
	if closeErr := root.Close(); readErr != nil || closeErr != nil {
		t.Fatalf("read %s: %v %v", jobProxyRecordsDocsPage, readErr, closeErr)
	}

	for _, want := range []string{
		"proxy-records?phase=plan\"", "proxy-records?phase=plan&after=2\"", "proxy-phase-ended", "`job:read-logs`",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("%s does not hold %q", jobProxyRecordsDocsPage, want)
		}
	}
}
