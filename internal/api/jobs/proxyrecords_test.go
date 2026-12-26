package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

const recordsURL = "/api/dustpan/v1/namespaces/acme/jobs/" + testJob + "/proxy-records"

// recordsAnswer is the answer of the route.
type recordsAnswer struct {
	Proxied     bool           `json:"proxied"`
	RulesDigest string         `json:"rulesDigest"`
	Allowed     int64          `json:"allowed"`
	Refused     int64          `json:"refused"`
	Last        int64          `json:"last"`
	More        bool           `json:"more"`
	ErrorCode   string         `json:"errorCode"`
	Records     []recordAnswer `json:"records"`
	// Completeness is null for a phase with no job proxy.
	Completeness *completenessAnswer `json:"completeness"`
}

// completenessAnswer says if records are missing.
type completenessAnswer struct {
	State   string `json:"state"`
	Missing *int64 `json:"missing"`
}

// recordAnswer is one record of the answer.
type recordAnswer struct {
	Seq     int64  `json:"seq"`
	Host    string `json:"host"`
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"`
	End     string `json:"end"`
	Status  *int   `json:"status"`
	Bytes   *int64 `json:"bytes"`
}

// text returns the record in one line. An absent status and an absent size are not 0.
func (r recordAnswer) text() string {
	numbers := "- -"
	if r.Status != nil && r.Bytes != nil {
		numbers = fmt.Sprintf("%d %d", *r.Status, *r.Bytes)
	}

	return fmt.Sprintf("%d %s %t %s %s", r.Seq, r.Host[:1], r.Allowed, numbers, r.End)
}

// recordPart returns one part of the request id to the host.
func recordPart(id int64, part proxyrecord.RecordPart, host string) proxyrecord.Record {
	r := proxyrecord.Record{
		ID:   id,
		Part: part,
		Time: time.Date(2026, time.December, 22, 10, 0, 0, 0, time.UTC),
		Operation: proxyrecord.Operation(
			jobproxy.OperationPlan,
		),
		Mode:   proxyrecord.Mode(jobproxy.ModeInspect),
		Method: http.MethodGet,
		Host:   host,
		Path:   "/v1",
		Rule:   "r",
		Reason: proxyrecord.RecordReasonNone,
		Status: 0,
		Bytes:  0,
	}

	if part == proxyrecord.PartEnd {
		r.Status, r.Bytes = http.StatusOK, 7
	}

	if part == proxyrecord.PartRefused {
		r.Reason = proxyrecord.RecordReasonNoRuleHost
	}

	return r
}

// proxyLines returns the stored form of the records.
func proxyLines(t *testing.T, records ...proxyrecord.Record) string {
	t.Helper()

	b, err := proxyrecord.NewRecordBatch(records)
	if err != nil {
		t.Fatal(err)
	}

	return string(b.Lines())
}

// proxiedJob returns a job whose plan phase has one proxy log for each version.
func proxiedJob(t *testing.T, versions ...string) job.Job {
	t.Helper()

	j := logJob(t, 4, phaseEnded)

	for i, v := range versions {
		log := *j.Phases[0].Steps[0].Log
		log.ID = v

		j.Phases[0].ProxyLogs = append(j.Phases[0].ProxyLogs, job.ProxyLog{
			Token:       int64(i) + 1,
			Owner:       "runner-1",
			Session:     "rps-1",
			RulesDigest: strings.Repeat("ab", 32),
			OpenedAt:    log.CreatedAt,
			EndedAt:     log.ClosedAt,
			EndedPhase:  false,
			Counts:      proxyrecord.RecordCounts{Allowed: 2, Refused: 1},
			Log:         &log,
			Mark:        &job.ProxyLogMark{Batches: 1, Missing: int64(i)},
		})
	}

	return j
}

func readRecords(t *testing.T, h testHandler, query string) (int, recordsAnswer) {
	t.Helper()

	rec := serve(t, h, request{method: http.MethodGet, path: recordsURL + query, token: testToken})

	var out recordsAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}

	return rec.Code, out
}

// twoLogs holds the records of two claims. The end of the first request comes
// after the start of the third, which has no end. The second claim uses the ID 3
// again.
func twoLogs(t *testing.T) *fakeLogs {
	t.Helper()

	const start, end, refused = proxyrecord.PartStart, proxyrecord.PartEnd, proxyrecord.PartRefused

	logs := newFakeLogs(fakeLog{data: "a step log\n", bad: "", err: nil})
	logs.put("jlv-p1", fakeLog{data: proxyLines(t,
		recordPart(1, start, "a.example.com"), recordPart(2, refused, "b.example.com"),
		recordPart(3, start, "c.example.com"), recordPart(1, end, "a.example.com"),
	), bad: "", err: nil})
	logs.put("jlv-p2", fakeLog{data: proxyLines(t,
		recordPart(3, start, "d.example.com"), recordPart(3, end, "d.example.com"),
	), bad: "", err: nil})

	return logs
}

// TestProxyRecordsPages checks the join of the two parts of a request, the order
// and the pages.
func TestProxyRecordsPages(t *testing.T) {
	t.Parallel()

	h := logHandler(t, logHolds(), newFakeJobs(proxiedJob(t, "jlv-p1", "jlv-p2")), twoLogs(t))

	for _, tt := range []struct {
		query string
		want  string
		last  int64
		more  bool
	}{
		{"", "1 a true 200 7 recorded, 2 b false 0 0 recorded, 3 c true - - not-recorded, 4 d true 200 7 recorded", 4, false},
		{"&limit=1", "1 a true 200 7 recorded", 1, true},
		{"&limit=1&after=1", "2 b false 0 0 recorded", 2, true},
		{"&limit=2&after=1", "2 b false 0 0 recorded, 3 c true - - not-recorded", 3, true},
		// The end of the same ID in the next claim is not the end of this request.
		{"&limit=1&after=2", "3 c true - - not-recorded", 3, true},
		{"&limit=1&after=3", "4 d true 200 7 recorded", 4, false},
		{"&after=4", "", 4, false},
		{"&after=9", "", 9, false},
	} {
		status, got := readRecords(t, h, "?phase=plan"+tt.query)

		items := make([]string, 0, len(got.Records))
		for _, r := range got.Records {
			items = append(items, r.text())
		}

		if status != http.StatusOK || strings.Join(items, ", ") != tt.want || got.Last != tt.last ||
			got.More != tt.more {
			t.Errorf("%q = %d %v, last %d, more %t; want %s, %d, %t", tt.query, status, items, got.Last, got.More,
				tt.want, tt.last, tt.more)
		}

		checkTwoLogs(t, tt.query, &got)
	}
}

// checkTwoLogs checks what each page of the phase with two proxy logs says of the phase.
func checkTwoLogs(t *testing.T, query string, got *recordsAnswer) {
	t.Helper()

	if !got.Proxied || got.Allowed != 4 || got.Refused != 2 ||
		got.RulesDigest != "sha256:"+strings.Repeat("ab", 32) {
		t.Errorf("%q: the phase = %+v, want 4 allowed, 2 refused and the digest", query, got)
	}

	// The second job proxy said that one record is missing.
	if c := got.Completeness; c == nil || c.State != "not-complete" || c.Missing == nil || *c.Missing != 1 {
		t.Errorf("%q: completeness = %+v, want not-complete with 1", query, c)
	}
}

// TestProxyRecordsOfAPhaseWithNoProxy checks the answer for a phase with no job
// proxy, and for a proxy log with no request.
func TestProxyRecordsOfAPhaseWithNoProxy(t *testing.T) {
	t.Parallel()

	empty := proxiedJob(t, "jlv-p1")
	empty.Phases[0].ProxyLogs[0].Log = nil
	empty.Phases[0].ProxyLogs[0].Counts = proxyrecord.RecordCounts{Allowed: 0, Refused: 0}

	for name, tt := range map[string]struct {
		job     job.Job
		proxied bool
	}{
		"no job proxy": {proxiedJob(t), false},
		"no request":   {empty, true},
	} {
		h := logHandler(t, logHolds(), newFakeJobs(tt.job), twoLogs(t))

		status, got := readRecords(t, h, "?phase=plan")
		if (got.Completeness != nil) != tt.proxied {
			t.Errorf("%s: completeness = %+v, want one only with a job proxy", name, got.Completeness)
		}

		if status != http.StatusOK || got.Proxied != tt.proxied || got.Records == nil || len(got.Records) != 0 {
			t.Errorf("%s = %d %+v, want 200, proxied %t and an empty list", name, status, got, tt.proxied)
		}
	}
}

// TestProxyRecordsDenials is the denial table of the route.
//
// Guards under test: Reads and Actions of the route, and the check of the
// namespace of the job.
func TestProxyRecordsDenials(t *testing.T) {
	t.Parallel()

	other := append(logHolds(), string(identity.ActionNamespaceRead)+" other",
		string(identity.ActionJobRead)+" opentofu:other/net", string(identity.ActionJobReadLogs)+" opentofu:other/net")

	for name, tt := range map[string]struct {
		holds  []string
		path   string
		token  string
		status int
	}{
		"both actions":      {logHolds(), recordsURL, testToken, http.StatusOK},
		"only job:read":     {holdsBoth(), recordsURL, testToken, http.StatusForbidden},
		"no action":         {nil, recordsURL, testToken, http.StatusNotFound},
		"no token":          {logHolds(), recordsURL, "", http.StatusUnauthorized},
		"another namespace": {other, strings.Replace(recordsURL, "acme", "other", 1), testToken, http.StatusNotFound},
	} {
		h := logHandler(t, tt.holds, newFakeJobs(proxiedJob(t, "jlv-p1")), twoLogs(t))

		rec := serve(t, h, request{method: http.MethodGet, path: tt.path + "?phase=plan", token: tt.token})
		if rec.Code != tt.status {
			t.Errorf("%s = %d %s, want %d", name, rec.Code, rec.Body.String(), tt.status)
		}

		if tt.status != http.StatusOK && strings.Contains(rec.Body.String(), "example.com") {
			t.Errorf("%s: the refusal shows a host: %s", name, rec.Body.String())
		}
	}
}

// TestProxyRecordsRefusesBadQueries is the hostile table of the query.
func TestProxyRecordsRefusesBadQueries(t *testing.T) {
	t.Parallel()

	h := logHandler(t, logHolds(), newFakeJobs(proxiedJob(t, "jlv-p1")), twoLogs(t))

	for query, want := range map[string]int{
		"":                     http.StatusBadRequest,
		"?phase=":              http.StatusBadRequest,
		"?phase=PLAN":          http.StatusBadRequest,
		"?phase=../plan":       http.StatusBadRequest,
		"?phase=plan&after=-1": http.StatusBadRequest,
		"?phase=plan&after=x":  http.StatusBadRequest,
		"?phase=plan&after=1" + strings.Repeat("0", 30): http.StatusBadRequest,
		"?phase=plan&limit=0":                           http.StatusBadRequest,
		"?phase=plan&limit=1001":                        http.StatusBadRequest,
		"?phase=plan&limit=x":                           http.StatusBadRequest,
		"?phase=plan&after=%zz":                         http.StatusBadRequest,
		"?phase=deliver":                                http.StatusNotFound,
		"?phase=plan&limit=1000&after=0":                http.StatusOK,
	} {
		if status, got := readRecords(t, h, query); status != want {
			t.Errorf("%q = %d %s, want %d", query, status, got.ErrorCode, want)
		}
	}
}

// TestProxyRecordsBadLogs checks that a log that is gone, that fails its check or
// that holds a changed line gives an error and no record.
func TestProxyRecordsBadLogs(t *testing.T) {
	t.Parallel()

	good := proxyLines(t, recordPart(1, proxyrecord.PartRefused, "a.example.com"))

	for name, tt := range map[string]struct {
		log    fakeLog
		status int
		code   string
	}{
		"gone":             {fakeLog{data: "", bad: "", err: secret.ErrShredded}, http.StatusGone, errcode.JobLogGone},
		"a missing chunk":  {fakeLog{data: good, bad: "", err: job.ErrNotFound}, http.StatusInternalServerError, ""},
		"a failed check":   {fakeLog{data: good, bad: good, err: secret.ErrDecrypt}, http.StatusInternalServerError, ""},
		"a changed line":   {fakeLog{data: good + "{\"id\":2}\n", bad: "", err: nil}, http.StatusInternalServerError, ""},
		"no line end":      {fakeLog{data: good + good[:len(good)-1], bad: "", err: nil}, http.StatusInternalServerError, ""},
		"half a line":      {fakeLog{data: good + good[:20], bad: "", err: nil}, http.StatusInternalServerError, ""},
		"a very long line": {fakeLog{data: strings.Repeat("a", 1<<20), bad: "", err: nil}, http.StatusInternalServerError, ""},
	} {
		logs := twoLogs(t)
		logs.put("jlv-p1", tt.log)

		h := logHandler(t, logHolds(), newFakeJobs(proxiedJob(t, "jlv-p1")), logs)

		// A page that is full must not hide the fault of the next line.
		status, got := readRecords(t, h, "?phase=plan&limit=1")
		if status != tt.status || got.ErrorCode == errcode.JobNotFound || len(got.Records) != 0 ||
			(tt.code != "" && got.ErrorCode != tt.code) {
			t.Errorf("%s = %d %+v, want %d %s and no record", name, status, got, tt.status, tt.code)
		}
	}
}

// TestProxyRecordsRouteIsDeclared checks the actions in the route table.
func TestProxyRecordsRouteIsDeclared(t *testing.T) {
	t.Parallel()

	h := logHandler(t, nil, newFakeJobs(), twoLogs(t))

	if !slices.ContainsFunc(h.Routes(), func(rt jobsapi.Route) bool {
		return strings.HasSuffix(rt.Path, "/proxy-records") && rt.Method == http.MethodGet &&
			slices.Equal(rt.Reads, []identity.Action{identity.ActionJobRead}) &&
			slices.Equal(rt.Actions, []identity.Action{identity.ActionJobReadLogs})
	}) {
		t.Error("the handler declares no route of the proxy records with job:read and job:read-logs")
	}
}

// TestProxyRecordsShareTheStreamLimit checks that a read of the records counts for
// the limit of open log streams, and that it gives its place back.
//
// Guard under test: acquire and release in getProxyRecords.
func TestProxyRecordsShareTheStreamLimit(t *testing.T) {
	t.Parallel()

	h := runningLogHandler(
		t,
		logOptions(func(o *jobsapi.LogOptions) { o.PerPrincipal = 1 }),
		newAuthorizer(logHolds()...),
	)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	for range 3 {
		if status, _ := readRecords(t, h, "?phase=plan"); status != http.StatusOK {
			t.Fatalf("a read with no open stream = %d, want 200", status)
		}
	}

	if first := openServerStream(t, srv); first.status != http.StatusOK {
		t.Fatalf("stream = %d, want 200", first.status)
	}

	if status, got := readRecords(t, h, "?phase=plan"); status != http.StatusTooManyRequests ||
		got.ErrorCode != errcode.JobLimit {
		t.Errorf("a read with an open stream = %d %s, want 429 %s", status, got.ErrorCode, errcode.JobLimit)
	}
}

// slowLogs waits before each read of a log.
type slowLogs struct {
	*fakeLogs

	wait time.Duration
}

func (s slowLogs) OpenLog(ctx context.Context, ns namespace.Name, version string) (io.ReadCloser, error) {
	rc, err := s.fakeLogs.OpenLog(ctx, ns, version)

	return slowReader{ReadCloser: rc, wait: s.wait}, err
}

// slowReader gives one byte after each wait.
type slowReader struct {
	io.ReadCloser

	wait time.Duration
}

func (s slowReader) Read(p []byte) (int, error) {
	<-time.NewTimer(s.wait).C

	n, err := s.ReadCloser.Read(p[:1])
	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}

	if err != nil {
		return n, fmt.Errorf("read the slow log: %w", err)
	}

	return n, nil
}

// TestProxyRecordsReadStops checks that a read ends at the time limit of a log stream and
// when the server stops, and that no part of a page leaves the server.
//
// Guards under test: the timeout of the context and the check of Stopping.
func TestProxyRecordsReadStops(t *testing.T) {
	t.Parallel()

	for name, mutate := range map[string]func(o *jobsapi.LogOptions){
		"the time limit": func(o *jobsapi.LogOptions) { o.MaxLife = 20 * time.Millisecond },
		"a server stop":  func(o *jobsapi.LogOptions) { o.Stopping = func() bool { return true } },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newWorkerHandler(t, newAuthorizer(logHolds()...), handlerDeps{
				jobs: newFakeJobs(proxiedJob(t, "jlv-p1")), units: nil, starter: nil, entries: nil,
				artifacts: slowLogs{fakeLogs: twoLogs(t), wait: time.Millisecond},
				logs:      logOptions(mutate), cursors: nil, planReaders: nil,
			}, nil)

			status, got := readRecords(t, h, "?phase=plan")
			if status != http.StatusServiceUnavailable || got.ErrorCode != errcode.JobRecordsReadStopped ||
				got.Records != nil {
				t.Errorf("read = %d %+v, want 503 %s and no record", status, got, errcode.JobRecordsReadStopped)
			}
		})
	}
}

// TestProxyRecordsStopLookingForAnEnd checks that a request with no end does not make each
// read take the whole log, and that the answer then says so.
//
// Guard under test: giveUp.
func TestProxyRecordsStopLookingForAnEnd(t *testing.T) {
	t.Parallel()

	const past = 50_000

	open := proxyLines(t, recordPart(1, proxyrecord.PartStart, "a.example.com"))
	end := proxyLines(t, recordPart(1, proxyrecord.PartEnd, "a.example.com"))
	other := proxyLines(t, recordPart(2, proxyrecord.PartRefused, "b.example.com"))

	for _, tt := range []struct {
		name  string
		lines int
		want  string
	}{
		// The first line after the page makes it full and does not count.
		{"the end at the limit", past, "1 a true 200 7 recorded"},
		{"the end after the limit", past + 1, "1 a true - - not-read"},
	} {
		logs := newFakeLogs(fakeLog{data: "a step log\n", bad: "", err: nil})
		logs.put("jlv-p1", fakeLog{data: open + strings.Repeat(other, tt.lines) + end, bad: "", err: nil})

		h := logHandler(t, logHolds(), newFakeJobs(proxiedJob(t, "jlv-p1")), logs)

		status, got := readRecords(t, h, "?phase=plan&limit=1")
		if status != http.StatusOK || len(got.Records) != 1 || got.Records[0].text() != tt.want || !got.More {
			t.Errorf("%s = %d %+v, want %s", tt.name, status, got, tt.want)
		}
	}
}

// TestProxyRecordsFullPageOpensNoLaterLog checks that a full page does not fail on a log
// that it does not need, and that a needed log with no content is not an unknown job.
//
// Guards under test: the check of full in readProxyRecords, and errRecordsMissing.
func TestProxyRecordsFullPageOpensNoLaterLog(t *testing.T) {
	t.Parallel()

	const refused = proxyrecord.PartRefused

	logs := newFakeLogs(fakeLog{data: "a step log\n", bad: "", err: nil})
	logs.put("jlv-p1", fakeLog{data: proxyLines(t,
		recordPart(1, refused, "a.example.com"), recordPart(2, refused, "b.example.com"),
	), bad: "", err: nil})

	h := logHandler(t, logHolds(), newFakeJobs(proxiedJob(t, "jlv-p1", "jlv-missing")), logs)

	if status, got := readRecords(t, h, "?phase=plan&limit=1"); status != http.StatusOK || len(got.Records) != 1 {
		t.Errorf("a full page = %d %+v, want 200 and one record", status, got)
	}

	if status, got := readRecords(t, h, "?phase=plan"); status != http.StatusInternalServerError ||
		got.ErrorCode == errcode.JobNotFound {
		t.Errorf("a missing log = %d %s, want 500 and not %s", status, got.ErrorCode, errcode.JobNotFound)
	}
}

// TestProxyRecordsDenialIsAudited checks that a refused read writes one denied entry with
// the action that the caller does not hold.
func TestProxyRecordsDenialIsAudited(t *testing.T) {
	t.Parallel()

	entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	h := newWorkerHandler(t, newAuthorizer(holdsBoth()...), handlerDeps{
		jobs: newFakeJobs(proxiedJob(t, "jlv-p1")), units: nil, starter: nil, entries: entries,
		artifacts: twoLogs(t), logs: fastLogs(), cursors: nil, planReaders: nil,
	}, nil)

	if status, _ := readRecords(t, h, "?phase=plan"); status != http.StatusForbidden {
		t.Fatalf("a read with only job:read = %d, want 403", status)
	}

	entries.mu.Lock()
	defer entries.mu.Unlock()

	if len(entries.entries) != 1 || entries.entries[0].Outcome != audit.OutcomeDenied ||
		entries.entries[0].Action != string(identity.ActionJobReadLogs) {
		t.Errorf("entries = %+v, want one denied entry of job:read-logs", entries.entries)
	}
}
