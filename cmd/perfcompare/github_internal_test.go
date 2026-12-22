package main

// The tests of the GitHub client are white-box: the binary has no setting for
// the address, so only the unexported constructor accepts a test server.

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/egress/egresshttp"
	"opendustpan.org/opendustpan/pkg/egress"
)

const (
	fakeAccess = "fake.value-1"
	measured   = `[{"name":"a.x","max":11,"unit":"ms","scope":"load"}]`
	firstPage  = "GET /repos/o/r/issues?creator=github-actions%5Bbot%5D&direction=asc&page=1&per_page=25&sort=created&state=open"
	summary    = "| a.x | max | 11 | 10 | ms | load | 42 |"
	overBody   = "a.x is over its budget in run 42.\n"
)

// answer is a status and a body of the fake server. With the status 0, the body
// is the complete answer with its status line and its headers.
type answer struct {
	status int
	body   string
}

// fakeGitHub answers each route from a table and records the requests. A route
// is the method and the path after the repository, or list for a list page.
type fakeGitHub struct {
	server  *httptest.Server
	answers map[string]answer
	// pages are the list pages. A page after the last one is empty.
	pages []string

	mu    sync.Mutex
	calls []string
	auth  []string
}

func newFakeGitHub(t *testing.T, pages ...string) *fakeGitHub {
	t.Helper()

	f := &fakeGitHub{server: nil, mu: sync.Mutex{}, calls: nil, auth: nil, pages: pages, answers: map[string]answer{
		"POST ":            {http.StatusCreated, `{}`},
		"POST /7/comments": {http.StatusCreated, `{}`},
		"PATCH /7":         {http.StatusOK, `{}`},
	}}
	f.server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)

	return f
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	call := r.Method + " " + r.URL.RequestURI()
	if len(body) > 0 {
		call += " " + string(body)
	}

	f.calls = append(f.calls, call)
	f.auth = append(f.auth, r.Header.Get("Authorization"))

	route := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/repos/o/r/issues")
	if r.Method == http.MethodGet {
		route = "list"
	}

	got, ok := f.answers[route]

	switch {
	case ok:
	case route != "list":
		got = answer{http.StatusNotFound, "no route " + route}
	default:
		got = answer{http.StatusOK, `[]`}

		for i, page := range f.pages {
			if r.URL.Query().Get("page") == string(rune('1'+i)) {
				got.body = page
			}
		}
	}

	if got.status == 0 {
		if err := writeRaw(w, got.body); err != nil {
			f.calls = append(f.calls, "write failed")
		}

		return
	}

	w.Header().Set("Location", "https://other.example/")
	w.WriteHeader(got.status)

	if _, err := io.WriteString(w, got.body); err != nil {
		f.calls = append(f.calls, "write failed")
	}
}

// writeRaw writes the bytes of text and closes the connection.
func writeRaw(w http.ResponseWriter, text string) error {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return fmt.Errorf("take the connection: %w", err)
	}

	_, err = io.WriteString(conn, text)

	return errors.Join(err, conn.Close())
}

// client makes the client of the binary for the test server: the same rules,
// but with loopback and the certificate of the server.
func (f *fakeGitHub) client() *http.Client {
	roots := x509.NewCertPool()
	roots.AddCert(f.server.Certificate())

	return httpClient(egress.Rules{Allow: nil, LoopbackForTests: true}, roots)
}

func (f *fakeGitHub) tracker() (*github, error) {
	return newGitHub(f.client(), f.server.URL, "o/r", fakeAccess)
}

// result is what one check gave.
type result struct {
	status         int
	stdout, stderr string
}

// runCheck runs the check command with -issues and the given client.
func runCheck(t *testing.T, budgets, measurements, runID string, issues func() (*github, error)) result {
	t.Helper()

	dir := t.TempDir()
	budgetsPath, measurementsPath := filepath.Join(dir, "b.json"), filepath.Join(dir, "m.json")

	err := errors.Join(os.WriteFile(budgetsPath, []byte(budgets), 0o600),
		os.WriteFile(measurementsPath, []byte(measurements), 0o600))
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr strings.Builder

	app := command{in: strings.NewReader(""), out: &stdout, errOut: &stderr, issues: issues}

	err = app.run(
		t.Context(),
		[]string{"check", "-budgets", budgetsPath, "-run-id", runID, "-issues", measurementsPath},
	)
	if err == nil {
		return result{0, stdout.String(), stderr.String()}
	}

	return result{exitStatus(err), stdout.String(), stderr.String() + err.Error()}
}

func budget(peak string) string {
	return `{"a.x":{"max":` + peak + `,"unit":"ms","scope":"load"}}`
}

// issue is an entry of the list with a title, an author and more fields.
func issue(title, login, kind, more string) string {
	return `{"number":7,"title":"` + title + `","state":"open","user":{"login":"` + login + `","type":"` + kind + `"}` + more + `}`
}

func ownIssue(title string) string { return issue(title, "github-actions[bot]", "Bot", "") }

func TestCheckIssues(t *testing.T) {
	t.Parallel()

	const (
		title   = "[nightly-perf] a.x"
		open    = `POST /repos/o/r/issues {"body":"` + `a.x is over its budget in run 42.\n`
		comment = `POST /repos/o/r/issues/7/comments {"body":"`
	)

	secondPage := strings.Replace(firstPage, "page=1", "page=2", 1)
	thirdPage := strings.Replace(firstPage, "page=1", "page=3", 1)
	empty := `[]`
	own := `[` + ownIssue(title+"2") + `,` + ownIssue(title) + `]`

	for _, tc := range []struct {
		name, budgets, measurements, runID string
		pages                              []string
		status                             int
		stdout, stderr                     string
		// calls are the starts of the requests. None means no request.
		calls []string
	}{
		{"no budget", `{}`, measured, "42", nil, 0, "1 record-only", "", nil},
		{"within budget", budget("11"), measured, "42", nil, 0, "No measurement is over", "", []string{firstPage}},
		{"recovery", budget("11"), measured, "42", []string{own}, 0, "No measurement is over", "", []string{
			firstPage, secondPage, `PATCH /repos/o/r/issues/7 {"state":"closed"}`, comment + "Recovered: a.x",
		}},
		{"breach", budget("10"), measured, "42", nil, 1, summary, "gh run view 42", []string{firstPage, open}},
		{"repeat breach", budget("10"), measured, "42", []string{own}, 1, summary, "gh run view 42", []string{
			firstPage, secondPage, comment + "a.x is over",
		}},
		{
			"issue on the second page", budget("10"), measured, "42",
			[]string{`[` + ownIssue("x") + `]`, own},
			1, summary, "",
			[]string{firstPage, secondPage, thirdPage, comment},
		},
		// The list has a filter, so this answer means that the filter failed.
		{
			"breach with the issue of a stranger", budget("10"), measured, "42",
			[]string{`[` + issue(title, "stranger", "User", "") + `]`},
			2, summary, "another author",
			[]string{firstPage, secondPage},
		},
		{
			"recovery with a user of the same login", budget("11"), measured, "42",
			[]string{`[` + issue(title, "github-actions[bot]", "User", "") + `]`},
			2, "", "another author",
			[]string{firstPage, secondPage},
		},
		{
			"pull request", budget("11"), measured, "42",
			[]string{`[` + issue(title, "github-actions[bot]", "Bot", `,"pull_request":{}`) + `]`},
			0, "", "",
			[]string{firstPage, secondPage},
		},
		{
			"pull request with a null value", budget("11"), measured, "42",
			[]string{`[` + issue(title, "github-actions[bot]", "Bot", `,"pull_request":null`) + `]`},
			0, "", "",
			[]string{firstPage, secondPage},
		},
		{"null list", budget("10"), measured, "42", []string{`null`}, 2, summary, "not a list of issues", []string{firstPage}},
		{"list that is not JSON", budget("10"), measured, "42", []string{`<html>`}, 2, summary, "decode issues", []string{firstPage}},
		{
			"budget with no measurement", `{"b":{"max":1,"unit":"ms","scope":"load"}}`, measured, "42", nil, 2,
			"with no measurement:\n\n- b\n", "no measurement for these budgets: b. Also, 0 of 1", nil,
		},
		{
			"breach and a budget with no measurement",
			`{"a.x":{"p50":1,"max":10,"unit":"ms","scope":"load"}}`, measured, "42", nil, 2,
			"- a.x (p50)\n", "a.x (p50). Also, 1 of 1 measurements are over budget",
			[]string{firstPage, open},
		},
		{"no measurement", budget("10"), empty, "42", nil, 2, "", "no measurement", nil},
		{"bad measurements", budget("10"), `x`, "42", nil, 2, "", "decode", nil},
		{"unit mismatch", strings.Replace(budget("10"), "ms", "s", 1), measured, "42", nil, 2, "", "a.x", nil},
		{"hostile run id", budget("10"), measured, "42`; id", nil, 2, "", "the run id must hold only", nil},
		{"no run id", budget("10"), measured, "", nil, 2, "", "check needs -run-id", nil},
	} {
		server := newFakeGitHub(t, tc.pages...)

		got := runCheck(t, tc.budgets, tc.measurements, tc.runID, server.tracker)
		if got.status != tc.status || !strings.Contains(got.stdout, tc.stdout) ||
			!strings.Contains(got.stderr, tc.stderr) {
			t.Errorf(
				"%s: exit %d, want %d\nstdout: %s\nstderr: %s",
				tc.name,
				got.status,
				tc.status,
				got.stdout,
				got.stderr,
			)
		}

		if !slices.EqualFunc(server.calls, tc.calls, strings.HasPrefix) {
			t.Errorf("%s: requests = %q, want %q", tc.name, server.calls, tc.calls)
		}

		for _, auth := range server.auth {
			if auth != "Bearer "+fakeAccess {
				t.Errorf("%s: a request has no correct Authorization header", tc.name)
			}
		}
	}
}

// The title and the body reach GitHub as JSON strings and nowhere else.
func TestOpenSendsJSON(t *testing.T) {
	t.Parallel()

	server := newFakeGitHub(t)

	client, err := server.tracker()
	if err != nil {
		t.Fatal(err)
	}
	defer client.client.CloseIdleConnections()

	want := map[string]string{"title": "x\"}\n../?a=b", "body": "$(id) \u2028 \"" + overBody}
	if err := client.Open(t.Context(), want["title"], want["body"]); err != nil {
		t.Fatal(err)
	}

	sent, found := strings.CutPrefix(server.calls[0], "POST /repos/o/r/issues ")

	got := map[string]string{}
	if err := json.Unmarshal([]byte(sent), &got); err != nil || !found {
		t.Fatalf("request = %q: %v", server.calls[0], err)
	}

	if got["title"] != want["title"] || got["body"] != want["body"] || len(got) != len(want) {
		t.Errorf("sent %q, want %q", got, want)
	}
}

// Each hostile answer ends the breach with status 2. The error names the breach
// count, quotes the answer, cuts it and never holds the token.
func TestHostileAnswers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, route string
		answer      answer
		want        string
		calls       int
	}{
		{"redirect to another host", "list", answer{http.StatusFound, ""}, egress.ErrRefused.Error(), 1},
		{"redirect of a write", "POST ", answer{http.StatusTemporaryRedirect, ""}, egress.ErrRefused.Error(), 2},
		{
			"answer over the limit", "list",
			answer{http.StatusOK, `[]` + strings.Repeat(" ", egress.MaxBodyBytes)},
			egresshttp.ErrTooLarge.Error(), 1,
		},
		{
			"redirect to the same host", "POST ",
			answer{0, "HTTP/1.1 307 Temporary Redirect\r\nLocation: /other\r\n\r\n"},
			egress.ErrRefused.Error(), 2,
		},
		{
			"token in the location", "list",
			answer{0, "HTTP/1.1 302 Found\r\nLocation: https://other.example/" + fakeAccess + "\r\n\r\n"},
			egress.ErrRefused.Error(), 1,
		},
		{
			"token in a location that is not a URL", "list",
			answer{0, "HTTP/1.1 302 Found\r\nLocation: ht!tp://%zz/" + fakeAccess + "\r\n\r\n"},
			"[token]", 1,
		},
		{"token as the status code", "list", answer{0, "HTTP/1.1 " + fakeAccess + " x\r\n\r\n"}, "[token]", 1},
		{"token in the status line", "list", answer{0, "bad " + fakeAccess + "\r\n\r\n"}, "[token]", 1},
		{"token as a header", "list", answer{0, "HTTP/1.1 200 OK\r\n" + fakeAccess + "\r\n\r\n"}, "[token]", 1},
		{
			"token as the transfer encoding", "list",
			answer{0, "HTTP/1.1 200 OK\r\nTransfer-Encoding: " + fakeAccess + "\r\n\r\n"},
			"[token]", 1,
		},
		{
			"token as the content length", "list",
			answer{0, "HTTP/1.1 200 OK\r\nContent-Length: " + fakeAccess + "\r\n\r\n"},
			"[token]", 1,
		},
		{
			"token at the cut", "POST ",
			answer{http.StatusForbidden, strings.Repeat("x", maxQuoted-len("unexpected status 403: ")-8) + fakeAccess},
			`x[token]"`, 2,
		},
		{
			"long number in the list", "list",
			answer{http.StatusOK, `[{"number":` + strings.Repeat("1", 5000) + `}]`},
			strings.Repeat("1", maxQuoted-len("json: cannot unmarshal number ")) + `"`, 1,
		},
		{"other success status", "POST ", answer{http.StatusOK, `{}`}, "unexpected status 200", 2},
		{"no list", "list", answer{http.StatusForbidden, `[]`}, "unexpected status 403", 1},
		{"new line in the answer", "POST ", answer{http.StatusForbidden, "boom\n::error::forged"}, `boom\n::error::forged"`, 2},
		{"token in the answer", "POST ", answer{http.StatusForbidden, "bad " + fakeAccess}, `bad [token]"`, 2},
		{
			"long answer", "POST ",
			answer{http.StatusForbidden, strings.Repeat("x", 5000)},
			`403: ` + strings.Repeat("x", maxQuoted-len("unexpected status 403: ")) + `"`, 2,
		},
	} {
		server := newFakeGitHub(t)
		server.answers[tc.route] = tc.answer

		got := runCheck(t, budget("10"), measured, "42", server.tracker)
		if got.status != statusFailed || !strings.Contains(got.stderr, "1 of 1 measurements are over budget") ||
			!strings.Contains(got.stderr, tc.want) || len(server.calls) != tc.calls {
			t.Errorf(
				"%s: exit %d after %d requests, want %q: %.600s",
				tc.name,
				got.status,
				len(server.calls),
				tc.want,
				got.stderr,
			)
		}

		// A part of the token is too much.
		if strings.Contains(got.stdout+got.stderr, fakeAccess[:6]) {
			t.Errorf("%s: the output holds a part of the token: %.900s", tc.name, got.stderr)
		}
	}
}

// More pages than the limit is an error, so a hidden issue gives no duplicate.
func TestHostilePages(t *testing.T) {
	t.Parallel()

	server := newFakeGitHub(t)
	server.answers["list"] = answer{http.StatusOK, `[` + ownIssue("x") + `]`}

	got := runCheck(t, budget("10"), measured, "42", server.tracker)
	if got.status != statusFailed || !strings.Contains(got.stderr, "more issue pages") ||
		len(server.calls) != maxPages {
		t.Errorf("exit %d after %d requests, want %d: %s", got.status, len(server.calls), maxPages, got.stderr)
	}
}

// An incomplete entry can be our issue, so the job must not open it again.
func TestHostileEntries(t *testing.T) {
	t.Parallel()

	const complete = `{"number":7,"title":"x","state":"open","user":{"login":"github-actions[bot]","type":"Bot"}}`

	for _, tc := range []struct{ name, old, changed string }{
		{"null", complete, `null`},
		{"no number", `"number":7,`, ``},
		{"number 0", `"number":7`, `"number":0`},
		{"number below 0", `"number":7`, `"number":-7`},
		{"no title", `"title":"x",`, ``},
		{"no state", `"state":"open",`, ``},
		{"closed", `"open"`, `"closed"`},
		{"no author", `"user":{"login":"github-actions[bot]","type":"Bot"}`, `"user":null`},
		{"no login", `"login":"github-actions[bot]",`, ``},
		{"no type", `,"type":"Bot"`, ``},
	} {
		// The incomplete entry comes after a complete one.
		server := newFakeGitHub(t, `[`+complete+`,`+strings.Replace(complete, tc.old, tc.changed, 1)+`]`)

		got := runCheck(t, budget("10"), measured, "42", server.tracker)
		if got.status != statusFailed || !strings.Contains(got.stderr, errEntry.Error()) || len(server.calls) != 1 {
			t.Errorf("%s: exit %d after the requests %q: %s", tc.name, got.status, server.calls, got.stderr)
		}
	}
}

// Comment and Close refuse a bad number without help from the list.
func TestHostileNumbers(t *testing.T) {
	t.Parallel()

	server := newFakeGitHub(t)

	client, err := server.tracker()
	if err != nil {
		t.Fatal(err)
	}
	defer client.client.CloseIdleConnections()

	for _, number := range []int{0, -7} {
		if err := client.Comment(t.Context(), number, "x"); !errors.Is(err, errNumber) {
			t.Errorf("Comment(%d) = %v, want errNumber", number, err)
		}

		if err := client.Close(t.Context(), number, "x"); !errors.Is(err, errNumber) {
			t.Errorf("Close(%d) = %v, want errNumber", number, err)
		}
	}

	if len(server.calls) != 0 {
		t.Errorf("requests = %q, want none", server.calls)
	}
}

// A failed read of the list is not repeated for the next title.
func TestFindFailsOnce(t *testing.T) {
	t.Parallel()

	server := newFakeGitHub(t)
	server.answers["list"] = answer{http.StatusBadGateway, ""}

	client, err := server.tracker()
	if err != nil {
		t.Fatal(err)
	}
	defer client.client.CloseIdleConnections()

	for _, title := range []string{"a", "b"} {
		if got, err := client.Find(t.Context(), title); !errors.Is(err, errStatus) {
			t.Errorf("Find(%q) = %v, %v, want errStatus", title, got, err)
		} else if errors.Unwrap(err) != nil {
			t.Error("the error gives its cause, and the text of the cause can hold the token")
		}
	}

	if len(server.calls) != 1 {
		t.Errorf("requests = %q, want one", server.calls)
	}
}

// Find gives only the exact title, and it reads the list one time.
func TestFindTitle(t *testing.T) {
	t.Parallel()

	server := newFakeGitHub(t, `[`+ownIssue("[nightly-perf] a.x")+`,`+ownIssue("[nightly-perf] A.x")+`]`)

	client, err := server.tracker()
	if err != nil {
		t.Fatal(err)
	}
	defer client.client.CloseIdleConnections()

	for title, want := range map[string]int{"[nightly-perf] a.x": 1, "[nightly-perf] a": 0} {
		got, err := client.Find(t.Context(), title)
		if err != nil || len(got) != want {
			t.Errorf("Find(%q) = %v, %v, want %d issues", title, got, err, want)
		}
	}

	if len(server.calls) != 2 {
		t.Errorf("requests = %q, want one read of two pages", server.calls)
	}
}

// A server that does not answer ends with the time limit of the request.
func TestCallEndsWithTheContext(t *testing.T) {
	t.Parallel()

	server := newFakeGitHub(t)

	client, err := server.tracker()
	if err != nil {
		t.Fatal(err)
	}
	defer client.client.CloseIdleConnections()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := client.Find(ctx, "x"); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestHostileSettings(t *testing.T) {
	t.Parallel()

	for _, repository := range []string{
		"", "o", "o/", "/r", "o/r/x", "o/..", "o/.", "../r", "o/r?x", "o/r#x", "o/r x", "o/r\n", "o/%2e%2e", "o@h/r", "-o/r",
		strings.Repeat("o", 40) + "/r", "o/" + strings.Repeat("r", 101),
	} {
		if _, err := newGitHub(http.DefaultClient, githubURL, repository, fakeAccess); !errors.Is(err, errRepository) {
			t.Errorf("repository %q: err = %v, want errRepository", repository, err)
		}
	}

	for _, repository := range []string{"o/r", "OpenDustpan/OpenDustpan", "o/.github", "o/a.b_c-d"} {
		if _, err := newGitHub(http.DefaultClient, githubURL, repository, fakeAccess); err != nil {
			t.Errorf("repository %q: %v", repository, err)
		}
	}

	for _, token := range []string{"", " ", "a b", "a\r\nX-Evil: 1", "a\n", strings.Repeat("a", 1001)} {
		_, err := newGitHub(http.DefaultClient, githubURL, "o/r", token)
		if !errors.Is(err, errToken) || err.Error() != errToken.Error() {
			t.Errorf("token of %d bytes: the error is not errToken alone", len(token))
		}
	}
}

// The close comes first, so a close that fails adds no comment each night.
func TestCloseFails(t *testing.T) {
	t.Parallel()

	server := newFakeGitHub(t, `[`+ownIssue("[nightly-perf] a.x")+`]`)
	server.answers["PATCH /7"] = answer{http.StatusForbidden, "no"}

	got := runCheck(t, budget("11"), measured, "42", server.tracker)
	if got.status != statusFailed || len(server.calls) != 3 || !strings.HasPrefix(server.calls[2], "PATCH ") {
		t.Errorf("exit %d after %q, want no comment", got.status, server.calls)
	}
}

// The binary sends the token to one host, over https, with a time limit and no
// redirect. No variable changes the host.
func TestGitHubFromEnvironment(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", fakeAccess)
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
	t.Setenv("GITHUB_API_URL", "https://other.example")
	t.Setenv("GH_HOST", "other.example")

	client, err := githubFromEnvironment()
	if err != nil {
		t.Fatal(err)
	}

	if client.issues != "https://api.github.com/repos/o/r/issues" || client.client.Timeout != egress.Timeout {
		t.Errorf("issues = %q, timeout = %s", client.issues, client.client.Timeout)
	}

	// The loopback server stands for an address that the rules refuse.
	server := newFakeGitHub(t)

	client.issues = server.server.URL

	if _, err := client.Find(t.Context(), "x"); !errors.Is(err, egress.ErrRefused) || len(server.calls) != 0 {
		t.Errorf("err = %v after %d requests, want a refusal", err, len(server.calls))
	}
}

// Plain http would send the token in clear text. The loopback address is open
// here, so only the scheme can stop the request.
func TestHostilePlainHTTP(t *testing.T) {
	t.Parallel()

	requests := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests <- struct{}{} }))
	t.Cleanup(server.Close)

	rules := egress.Rules{Allow: nil, LoopbackForTests: true}

	client, err := newGitHub(httpClient(rules, nil), server.URL, "o/r", fakeAccess)
	if err != nil {
		t.Fatal(err)
	}
	defer client.client.CloseIdleConnections()

	if _, err := client.Find(t.Context(), "x"); !errors.Is(err, egress.ErrRefused) || len(requests) != 0 {
		t.Errorf("err = %v after %d requests, want a refusal", err, len(requests))
	}
}
