//go:build e2e

package e2e_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// jobProxyRecordsDocsPage is the guide whose commands TestJobProxyRecords runs.
const jobProxyRecordsDocsPage = "docs/guides/job-proxy-records.md"

// proxyRecordsPage is the answer of the read route.
type proxyRecordsPage struct {
	Proxied     bool   `json:"proxied"`
	RulesDigest string `json:"rulesDigest"`
	Allowed     int    `json:"allowed"`
	Refused     int    `json:"refused"`
	Last        int    `json:"last"`
	More        bool   `json:"more"`
	Records     []struct {
		Seq     int    `json:"seq"`
		Host    string `json:"host"`
		Path    string `json:"path"`
		Allowed bool   `json:"allowed"`
		Reason  string `json:"reason"`
		Status  int    `json:"status"`
		End     string `json:"end"`
	} `json:"records"`
}

// TestJobProxyRecords sends the records of a job proxy with the sender of the
// launcher to the real server binary, ends the phase, and reads the records with
// the commands of the guide: an allowed request, a refused one, and one that began
// just before the end of the phase. The audit log has one entry with the counts.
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
func jobProxyRecord(id int64, part jobproxy.RecordPart, host string, status int) jobproxy.Record {
	reason := jobproxy.RecordReasonNone
	if part == jobproxy.PartRefused {
		reason = jobproxy.RecordReason(proxy.ReasonNoRuleHost)
	}

	return jobproxy.Record{
		ID: id, Part: part, Time: time.Now().UTC(), Operation: jobproxy.OperationPlan, Mode: jobproxy.ModeInspect,
		Method: http.MethodGet, Host: host, Path: "/v1/items", Rule: "", Reason: reason, Status: status, Bytes: 0,
	}
}

// recordsAProxiedPhase runs a phase with a job proxy and returns its job.
func recordsAProxiedPhase(t *testing.T, env *e2e.Env) string {
	t.Helper()

	ctx := t.Context()
	c := claimAPhase(t, env)
	handoff := c.runner.ProxyHandoff(ctx, t, c.operation)
	launcher := env.OpenSession(ctx, t, c.handoff)

	opened, status, body := env.OpenProxySession(ctx, t, handoff)
	if status != http.StatusOK {
		t.Fatalf("open the proxy session = %d %s, want 200", status, body)
	}

	wantWrongKind(t, "a launcher session sends records", func() (int, []byte) {
		return launcher.Post(ctx, t, strings.Replace(protocol.PathProxyRecords, "{seq}", "0", 1), nil)
	})

	sender := opened.Records()

	for seq, batch := range [][]jobproxy.Record{
		{
			jobProxyRecord(1, jobproxy.PartStart, "api.example.com", 0),
			jobProxyRecord(2, jobproxy.PartRefused, "other.example.com", http.StatusForbidden),
		},
		{
			jobProxyRecord(1, jobproxy.PartEnd, "api.example.com", http.StatusOK),
			jobProxyRecord(3, jobproxy.PartStart, "last.example.com", 0),
		},
	} {
		if err := sender.SendRecords(ctx, seq, batch); err != nil {
			t.Fatalf("send batch %d: %v", seq, err)
		}
	}

	wantNoContent(t, "finish the phase", func() (int, []byte) {
		return launcher.Post(ctx, t, protocol.PathSessionFinish, protocol.Finish{Succeeded: false, Message: "stop"})
	})

	late := []jobproxy.Record{jobProxyRecord(3, jobproxy.PartEnd, "last.example.com", http.StatusOK)}
	if err := sender.SendRecords(ctx, 2, late); !errors.Is(err, proxy.ErrRecordsEnded) {
		t.Fatalf("send a batch after the end of the phase = %v, want %v", err, proxy.ErrRecordsEnded)
	}

	return c.job
}

// readsJobProxyRecords reads the records of job in two pages, and the audit entry
// of its phase.
func readsJobProxyRecords(t *testing.T, env *e2e.Env, job string) {
	t.Helper()

	path := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/jobs/" + job + "/proxy-records?phase=plan"

	first := jobProxyRecordsPage(t, env, path+"&limit=2")
	if !first.Proxied || !strings.HasPrefix(first.RulesDigest, "sha256:") || first.Allowed != 2 || first.Refused != 1 ||
		!first.More || first.Last != 2 || len(first.Records) != 2 {
		t.Fatalf("first page = %+v, want two of the three requests", first)
	}

	if r := first.Records[0]; r.Host != "api.example.com" || !r.Allowed || r.End != "recorded" || r.Status != http.StatusOK {
		t.Errorf("the allowed request = %+v", r)
	}

	if r := first.Records[1]; r.Host != "other.example.com" || r.Allowed || r.Reason != string(proxy.ReasonNoRuleHost) {
		t.Errorf("the refused request = %+v", r)
	}

	second := jobProxyRecordsPage(t, env, path+"&after=2")
	if second.More || len(second.Records) != 1 {
		t.Fatalf("second page = %+v, want the last request", second)
	}

	if r := second.Records[0]; r.Host != "last.example.com" || !r.Allowed || r.End != "not-recorded" {
		t.Errorf("the request just before the end = %+v, want it with no end", r)
	}

	status, body, err := env.APIStatus(t.Context(), http.MethodGet, "/api/audit/entries?organization="+e2e.Namespace, "")
	if err != nil || status != http.StatusOK || strings.Count(body, "proxy-phase-ended") != 1 {
		t.Errorf("audit entries = %d, %v with %d entries for the phase, want 1", status, err,
			strings.Count(body, "proxy-phase-ended"))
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
