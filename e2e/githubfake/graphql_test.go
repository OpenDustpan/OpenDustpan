package githubfake_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e/githubfake"
)

type gqlOut struct {
	Data   gqlData  `json:"data"`
	Errors []gqlErr `json:"errors"`
}

type gqlData struct {
	Create *gqlCreate `json:"createCommitOnBranch"`
}

type gqlCreate struct {
	Commit gqlCommit `json:"commit"`
}

type gqlCommit struct {
	OID string `json:"oid"`
}

type gqlErr struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// mutation returns the call that commits content to path on branch and
// deletes stacks/stage.yaml.
func mutation(t *testing.T, branch, head, path, content string) string {
	t.Helper()

	in := map[string]any{
		"branch":          map[string]string{"repositoryNameWithOwner": "acme/infra", "branchName": branch},
		"message":         map[string]string{"headline": "Edit", "body": "Dustpan-Job: j-1"},
		"expectedHeadOid": head,
		"fileChanges": map[string]any{
			"additions": []map[string]string{
				{"path": path, "contents": base64.StdEncoding.EncodeToString([]byte(content))},
			},
			"deletions": []map[string]string{{"path": "stacks/stage.yaml"}},
		},
	}

	body, err := json.Marshal(map[string]any{
		"query":     "mutation($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input: $input) { commit { oid } } }",
		"variables": map[string]any{"input": in},
	})
	if err != nil {
		t.Fatal(err)
	}

	return string(body)
}

func TestCreateCommitOnBranch(t *testing.T) {
	t.Parallel()

	f, first := newFake(t)
	c := newClient(t, f)

	a := c.do(http.MethodPost, "/graphql", f.UserToken(), mutation(t, "main", first.ID, "new.txt", "new"))
	wantStatus(t, a, http.StatusOK)

	out := decode[gqlOut](t, a.body)
	if out.Data.Create == nil {
		t.Fatalf("answer = %s", a.body)
	}

	head, err := f.Head("acme/infra", "main")
	if err != nil || head.ID != out.Data.Create.Commit.OID || head.Parent != first.ID {
		t.Fatalf("head = %+v, err %v, want %s on top of %s", head, err, out.Data.Create.Commit.OID, first.ID)
	}

	if !strings.Contains(head.Message, "Dustpan-Job: j-1") {
		t.Fatalf("message = %q", head.Message)
	}

	wantStatus(
		t,
		c.do(http.MethodGet, "/repos/acme/infra/contents/stacks/stage.yaml?ref=main", f.UserToken(), ""),
		http.StatusNotFound,
	)
	wantStatus(t, c.do(http.MethodGet, "/repos/acme/infra/contents/new.txt?ref=main", f.UserToken(), ""), http.StatusOK)
}

// TestBusyCommits answers 503 to one commit call. The next call makes the commit,
// and Files gives its files.
func TestBusyCommits(t *testing.T) {
	t.Parallel()

	f, first := newFake(t)
	c := newClient(t, f)
	body := mutation(t, "main", first.ID, "new.txt", "new")

	f.BusyCommits(1)
	wantStatus(t, c.do(http.MethodPost, "/graphql", f.UserToken(), body), http.StatusServiceUnavailable)

	if head, err := f.Head("acme/infra", "main"); err != nil || head.ID != first.ID {
		t.Fatalf("head = %+v, %v; want no commit of the busy call", head, err)
	}

	wantStatus(t, c.do(http.MethodPost, "/graphql", f.UserToken(), body), http.StatusOK)

	files, err := f.Files("acme/infra", "main")
	if err != nil || string(files["new.txt"]) != "new" {
		t.Fatalf("files = %q, %v; want new.txt of the commit", files, err)
	}

	if _, found := files["stacks/stage.yaml"]; found {
		t.Fatal("the files have one that the commit deleted")
	}

	if _, err = f.Files("acme/infra", "gone"); !errors.Is(err, githubfake.ErrNoRef) {
		t.Fatalf("the files of no branch = %v, want ErrNoRef", err)
	}

	if _, err = f.Files("acme/gone", "main"); !errors.Is(err, githubfake.ErrNoRepo) {
		t.Fatalf("the files of no repository = %v, want ErrNoRepo", err)
	}
}

func TestCreateCommitOnBranchErrors(t *testing.T) {
	t.Parallel()

	f, first := newFake(t)
	c := newClient(t, f)

	mustPush(t, f, "stale", map[string][]byte{"p": []byte("p")})
	locked := mustPush(t, f, "locked", map[string][]byte{"p": []byte("p")})

	if err := f.Protect("acme/infra", "locked"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		branch string
		head   string
		want   string
	}{
		{"a head that moved is stale", "stale", first.ID, "STALE_DATA"},
		{"a missing branch is not found", "nope", first.ID, "NOT_FOUND"},
		{"a protected branch is refused", "locked", locked.ID, "FORBIDDEN"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a := c.do(http.MethodPost, "/graphql", f.UserToken(), mutation(t, tc.branch, tc.head, "x", "x"))

			out := decode[gqlOut](t, a.body)
			if len(out.Errors) != 1 || out.Errors[0].Type != tc.want || out.Data.Create != nil {
				t.Fatalf("answer = %s, want the type %s", a.body, tc.want)
			}
		})
	}
}

func TestCreateCommitOnBranchNeedsWriteAccess(t *testing.T) {
	t.Parallel()

	f, first := newFake(t)
	c := newClient(t, f)
	token := installationToken(t, c, `{"permissions":{"contents":"read","metadata":"read"}}`)

	out := decode[gqlOut](t, c.do(http.MethodPost, "/graphql", token, mutation(t, "main", first.ID, "x", "x")).body)
	if len(out.Errors) != 1 || out.Errors[0].Type != "FORBIDDEN" {
		t.Fatalf("answer = %+v", out)
	}
}

func TestGraphQLOtherQueriesAndNoCredential(t *testing.T) {
	t.Parallel()

	f, first := newFake(t)
	c := newClient(t, f)

	out := decode[gqlOut](t, c.do(http.MethodPost, "/graphql", f.UserToken(), `{"query":"{ viewer { login } }"}`).body)
	if len(out.Errors) != 1 || !strings.Contains(out.Errors[0].Message, "serves only createCommitOnBranch") {
		t.Fatalf("answer = %+v", out)
	}

	wantStatus(
		t,
		c.do(http.MethodPost, "/graphql", "", mutation(t, "main", first.ID, "x", "x")),
		http.StatusUnauthorized,
	)
}

func TestCreateCommitOnBranchRefusesTheDeleteOfAMissingFile(t *testing.T) {
	t.Parallel()

	f, first := newFake(t)
	c := newClient(t, f)

	// The mutation deletes stacks/stage.yaml. The second call deletes it again.
	done := decode[gqlOut](
		t,
		c.do(http.MethodPost, "/graphql", f.UserToken(), mutation(t, "main", first.ID, "x", "x")).body,
	)
	if done.Data.Create == nil {
		t.Fatalf("first answer = %+v", done)
	}

	again := decode[gqlOut](
		t,
		c.do(
			http.MethodPost,
			"/graphql",
			f.UserToken(),
			mutation(t, "main", done.Data.Create.Commit.OID, "y", "y"),
		).body,
	)
	if len(again.Errors) != 1 || again.Errors[0].Type != "UNPROCESSABLE" || again.Data.Create != nil {
		t.Fatalf("second answer = %+v", again)
	}

	if head, err := f.Head("acme/infra", "main"); err != nil || head.ID != done.Data.Create.Commit.OID {
		t.Fatalf("head = %+v, %v; want the first commit", head, err)
	}
}

// refsMutation returns the call that sets ref from before to after.
func refsMutation(t *testing.T, repoID, ref, before, after string) string {
	t.Helper()

	body, err := json.Marshal(map[string]any{
		"query": "mutation($input: UpdateRefsInput!) { updateRefs(input: $input) { clientMutationId } }",
		"variables": map[string]any{"input": map[string]any{
			"repositoryId": repoID,
			"refUpdates":   []map[string]string{{"name": ref, "beforeOid": before, "afterOid": after}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	return string(body)
}

// TestDeleteUsesUpNoCommitFault deletes a branch while the next commit call has a fault.
// The delete works, and the fault stays for the commit call.
func TestDeleteUsesUpNoCommitFault(t *testing.T) {
	t.Parallel()

	for name, fault := range map[string]func(*githubfake.Fake){
		"busy":        func(f *githubfake.Fake) { f.BusyCommits(1) },
		"lost answer": func(f *githubfake.Fake) { f.LoseAnswers(1) },
	} {
		f, first := newFake(t)
		c := newClient(t, f)

		wantStatus(t, c.do(http.MethodPost, "/repos/acme/infra/git/refs", f.UserToken(),
			`{"ref":"refs/heads/old","sha":"`+first.ID+`"}`), http.StatusCreated)

		id, isText := decode[map[string]any](
			t, c.do(http.MethodGet, "/repos/acme/infra", f.UserToken(), "").body,
		)["node_id"].(string)
		if !isText {
			t.Fatal("the repository has no node_id")
		}

		fault(f)

		remove := refsMutation(t, id, "refs/heads/old", first.ID, strings.Repeat("0", len(first.ID)))
		wantStatus(t, c.do(http.MethodPost, "/graphql", f.UserToken(), remove), http.StatusOK)

		if _, err := f.Head("acme/infra", "old"); !errors.Is(err, githubfake.ErrNoRef) {
			t.Errorf("%s: head of the deleted branch = %v, want ErrNoRef", name, err)
		}

		commit := mutation(t, "main", first.ID, "new.txt", "new")
		wantStatus(t, c.do(http.MethodPost, "/graphql", f.UserToken(), commit), http.StatusServiceUnavailable)
	}
}

// TestUpdateRefsDeletesABranch checks that the delete compares the head.
func TestUpdateRefsDeletesABranch(t *testing.T) {
	t.Parallel()

	f, first := newFake(t)
	c := newClient(t, f)

	id, isText := decode[map[string]any](
		t, c.do(http.MethodGet, "/repos/acme/infra", f.UserToken(), "").body,
	)["node_id"].(string)
	if !isText {
		t.Fatal("the repository has no node_id")
	}

	zero := strings.Repeat("0", 40)

	wantStatus(t, c.do(http.MethodPost, "/repos/acme/infra/git/refs", f.UserToken(),
		`{"ref":"refs/heads/dustpan/j-1","sha":"`+first.ID+`"}`), http.StatusCreated)

	wantStatus(t, c.do(http.MethodPost, "/repos/acme/infra/git/refs", f.UserToken(),
		`{"ref":"refs/heads/dustpan/locked","sha":"`+first.ID+`"}`), http.StatusCreated)

	if err := f.Protect("acme/infra", "dustpan/locked"); err != nil {
		t.Fatal(err)
	}

	for name, body := range map[string]string{
		"a protected branch": refsMutation(t, id, "refs/heads/dustpan/locked", first.ID, zero),
		"no expected head":   refsMutation(t, id, "refs/heads/dustpan/j-1", "", zero),
		"another head":       refsMutation(t, id, "refs/heads/dustpan/j-1", strings.Repeat("a", 40), zero),
		"a missing branch":   refsMutation(t, id, "refs/heads/dustpan/j-2", first.ID, zero),
		"a short name":       refsMutation(t, id, "dustpan/j-1", first.ID, zero),
		"an update":          refsMutation(t, id, "refs/heads/dustpan/j-1", first.ID, first.ID),
		"another repository": refsMutation(t, "R_x", "refs/heads/dustpan/j-1", first.ID, zero),
	} {
		out := decode[gqlOut](t, c.do(http.MethodPost, "/graphql", f.UserToken(), body).body)
		if len(out.Errors) != 1 {
			t.Errorf("%s: answer = %+v, want one error", name, out)
		}
	}

	const branch = "/repos/acme/infra/branches/dustpan/j-1"

	wantStatus(t, c.do(http.MethodGet, branch, f.UserToken(), ""), http.StatusOK)

	remove := refsMutation(t, id, "refs/heads/dustpan/j-1", first.ID, zero)

	reader := installationToken(t, c, "")
	if out := decode[gqlOut](t, c.do(http.MethodPost, "/graphql", reader, remove).body); len(out.Errors) != 1 ||
		out.Errors[0].Type != "FORBIDDEN" {
		t.Errorf("a delete with contents read: answer = %+v, want FORBIDDEN", out)
	}

	out := decode[gqlOut](t, c.do(http.MethodPost, "/graphql", f.UserToken(), remove).body)
	if len(out.Errors) != 0 {
		t.Fatalf("answer = %+v, want no error", out)
	}

	wantStatus(t, c.do(http.MethodGet, branch, f.UserToken(), ""), http.StatusNotFound)
}
