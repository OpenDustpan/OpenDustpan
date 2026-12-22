//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// auditListDocsPage is the guide that this step runs.
const auditListDocsPage = "docs/guides/audit-log.md"

// TestE2EAuditListDocsPage proves that the paging loop of the audit guide
// runs as written, and that the three errors of the guide answer with their
// codes. The loop runs with the address and the token of the test server, and
// with a page of one entry, so that a log of a few entries needs more than one
// page.
func TestE2EAuditListDocsPage(t *testing.T) {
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

			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)

			auditListDocsScenario(t.Context(), t, env)
		})
	}
}

// auditListDocsScenario runs the loop and the error requests of the page.
func auditListDocsScenario(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	loop := auditListDocsLoop(t)

	env.PrepareFreshAdmin(ctx, t)

	want, err := fetchAuditEntries(ctx, env, "@server")
	if err != nil {
		t.Fatalf("list @server audit entries: %v", err)
	}

	if len(want) < 2 {
		t.Fatalf("the log of @server holds %d entries, want 2 or more to need two pages", len(want))
	}

	script := strings.NewReplacer(
		"https://dustpan.example", env.URL,
		"organization=acme", "organization=@server",
		"pageSize=200", "pageSize=1",
	).Replace(loop)

	cmd := exec.CommandContext(ctx, "bash", "-s")
	cmd.Stdin = strings.NewReader(script)
	cmd.Env = append(os.Environ(), "DUSTPAN_ADMIN_TOKEN="+env.AdminToken(), "CURL_CA_BUNDLE="+env.CABundle())

	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("the loop of the page failed: %v: %s", runErr, out)
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(want) {
		t.Fatalf("the loop wrote %d entries, want %d: %s", len(lines), len(want), out)
	}

	for _, line := range lines {
		var entry auditListItem
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Sequence == 0 {
			t.Fatalf("a line of the loop is not an entry: %v: %s", err, line)
		}
	}

	checkAuditListDocsErrors(ctx, t, env)
	checkAuditListDocsObject(ctx, t, env)
	checkAuditListDocsBadToken(ctx, t, env, script)
}

// checkAuditListDocsBadToken runs the loop of the page with a token that the
// server refuses. The loop must end by itself and show the error answer. A
// loop that sends the next request with a token of "null" repeats until the
// time limit.
func checkAuditListDocsBadToken(ctx context.Context, t *testing.T, env *e2e.Env, script string) {
	t.Helper()

	limited, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(limited, "bash", "-s")
	cmd.Stdin = strings.NewReader(script)
	cmd.Env = append(os.Environ(), "DUSTPAN_ADMIN_TOKEN=not-a-token", "CURL_CA_BUNDLE="+env.CABundle())

	out, runErr := cmd.CombinedOutput()
	if limited.Err() != nil {
		t.Fatalf("the loop did not end with a refused token: %v: %.500s", limited.Err(), out)
	}

	if runErr == nil && !strings.Contains(string(out), "errorCode") {
		t.Fatalf("the loop ended without an error and without the answer of the server: %s", out)
	}
}

// auditListDocsLoop returns the paging loop of the page: the shell block that
// starts with token="".
func auditListDocsLoop(t *testing.T) string {
	t.Helper()

	root, err := os.OpenRoot("..")
	if err != nil {
		t.Fatalf("open the repository: %v", err)
	}

	data, readErr := root.ReadFile(auditListDocsPage)
	if closeErr := root.Close(); readErr != nil || closeErr != nil {
		t.Fatalf("read %s: %v %v", auditListDocsPage, readErr, closeErr)
	}

	_, rest, ok := strings.Cut(string(data), "```sh\ntoken=\"\"\n")
	if !ok {
		t.Fatalf("%s holds no paging loop", auditListDocsPage)
	}

	body, _, ok := strings.Cut(rest, "```")
	if !ok {
		t.Fatalf("the paging loop of %s has no end", auditListDocsPage)
	}

	return "token=\"\"\n" + body
}

// checkAuditListDocsObject proves that objectID limits the list to the entries
// of one object. It makes and deletes two stacks, takes the object ID of an
// entry of the whole list, and compares the filtered list with the entries of
// that object.
func checkAuditListDocsObject(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	env.CreateNamespace(ctx, t, "objects")

	for _, stack := range []string{"one", "two"} {
		status, body, err := env.APIStatus(ctx, http.MethodPost, "/api/stacks/objects/web", `{"stackName":"`+stack+`"}`)
		if err != nil || status != http.StatusOK {
			t.Fatalf("make the stack %s: %d, %v: %s", stack, status, err, body)
		}

		status, body, err = env.APIStatus(ctx, http.MethodDelete, "/api/stacks/objects/web/"+stack, "")
		if err != nil || status != http.StatusNoContent {
			t.Fatalf("delete the stack %s: %d, %v: %s", stack, status, err, body)
		}
	}

	all := auditObjectIDs(ctx, t, env, "")

	i := slices.IndexFunc(all, func(id string) bool { return id != "" })
	if i < 0 {
		t.Fatalf("no entry of the namespace has an object ID: %q", all)
	}

	id := all[i]

	want := slices.DeleteFunc(slices.Clone(all), func(got string) bool { return got != id })
	if len(want) == len(all) {
		t.Fatalf("each entry of the namespace is of the object %s, want an entry of another object", id)
	}

	if got := auditObjectIDs(ctx, t, env, "&objectID="+url.QueryEscape(id)); !slices.Equal(got, want) {
		t.Fatalf("the list with objectID=%s holds the objects %q, want %q", id, got, want)
	}
}

// auditObjectIDs returns the object ID of each entry of one page of the
// namespace objects, newest first. The page holds the whole log.
func auditObjectIDs(ctx context.Context, t *testing.T, env *e2e.Env, filter string) []string {
	t.Helper()

	status, body, err := env.APIStatus(
		ctx, http.MethodGet, "/api/audit/entries?organization=objects&pageSize=200"+filter, "",
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET entries%s answers %d, %v: %s, want 200", filter, status, err, body)
	}

	var page struct {
		NextPageToken string          `json:"nextPageToken"`
		Entries       []auditListItem `json:"entries"`
	}

	if err := json.Unmarshal([]byte(body), &page); err != nil || page.NextPageToken != "" {
		t.Fatalf("decode the entries%s: %v, next page %q, want one page", filter, err, page.NextPageToken)
	}

	ids := make([]string, 0, len(page.Entries))
	for i := range page.Entries {
		ids = append(ids, page.Entries[i].ObjectID)
	}

	return ids
}

// checkAuditListDocsErrors sends the requests of the error table of the page
// and checks the code of each answer and that the text names what to send.
func checkAuditListDocsErrors(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	cases := []struct {
		query string
		code  string
	}{
		{"organization=@server&pageSize=201", "request.page-size-invalid"},
		{"organization=@server&pageToken=not-a-token", "request.page-token-invalid"},
		{"organization=@server&page[number]=1", "request.invalid-query"},
		{"organization=@server&objectID=not%20an%20ID", "request.invalid-query"},
		{"organization=@server&objectID=a&objectID=b", "request.invalid-query"},
		{"organization=@server&objectID=a;b", "request.invalid-query"},
	}

	for _, tc := range cases {
		status, body, err := env.APIStatus(ctx, http.MethodGet, "/api/audit/entries?"+tc.query, "")
		if err != nil || status != http.StatusBadRequest {
			t.Fatalf("GET ?%s answers %d, %v: %s, want 400", tc.query, status, err, body)
		}

		var answer struct {
			ErrorCode string `json:"errorCode"`
			Message   string `json:"message"`
		}

		if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.ErrorCode != tc.code ||
			!strings.Contains(answer.Message, "send") {
			t.Fatalf("GET ?%s answers %q %q (%v), want %s and a text that says what to send",
				tc.query, answer.ErrorCode, answer.Message, err, tc.code)
		}
	}
}
