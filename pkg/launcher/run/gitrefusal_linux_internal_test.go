//go:build linux

package run

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/helper"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// askGit sends one git request over the socket at path and returns the answer.
func askGit(t *testing.T, path string, req helper.Request) string {
	t.Helper()

	line, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("encode the request: %v", err)
	}

	c := dialHelper(t, path)
	sendAll(c, append(line, '\n'))

	return string(readReply(t, c))
}

// gitFor returns the git request for the host of the credential with path.
func gitFor(path string) helper.Request {
	return helper.Request{Kind: helper.KindGit, Host: gitTestHost, Path: path, PathInvalid: false}
}

// refusedLine returns the answer line of a refusal.
func refusedLine(reason protocol.GitRefusedReason) string {
	return `{"refused":"` + string(reason) + `"}` + "\n"
}

// TestHelperServerGitRepository sends the path of a git request straight to the
// socket, as if the helper program checked nothing. Only the repository of the
// credential gets the token. Each other path gets a refusal with its reason and
// leaves one record for the end of the step. The record names a repository only
// for the reason git-other-repository, and never a token
// or a run variable.
//
// Removal test: remove the comparison of gitRefusal, and the rows of another
// repository get the token. Remove the check of an empty path, of PathInvalid,
// of RepositoryOf, of a token or of a run variable, and the rows of that check fail.
func TestHelperServerGitRepository(t *testing.T) {
	t.Parallel()

	const (
		noPath = protocol.GitRefusedNoPath
		bad    = protocol.GitRefusedPath
		other  = protocol.GitRefusedRepository
	)

	hidden, err := launcher.NewRunVariables([]launcher.RunVariable{
		{Name: "a", Value: `"hidden-value"`}, {Name: "b", Value: `"acme/hidden.git"`},
	})
	if err != nil {
		t.Fatalf("NewRunVariables: %v", err)
	}

	longest := "acme/" + strings.Repeat("a", helper.MaxRepository-len("acme/"))

	rows := []struct {
		name   string
		req    helper.Request
		reason protocol.GitRefusedReason
		repo   string
	}{
		{"the repository", gitFor("acme/infra"), "", ""},
		{"the repository with .git", gitFor("acme/infra.git"), "", ""},
		{"a slash at the end", gitFor("acme/infra.git/"), "", ""},
		{"the address of Git LFS", gitFor("acme/infra.git/info/lfs"), "", ""},
		{"another letter case", gitFor("ACME/Infra.git"), "", ""},

		{"no path", gitFor(""), noPath, ""},
		{
			"a path that the helper refused",
			helper.Request{Kind: helper.KindGit, Host: gitTestHost, Path: "", PathInvalid: true},
			bad, "",
		},
		{"another repository", gitFor("acme/other.git"), other, "acme/other"},
		{"another owner", gitFor("evil/infra.git"), other, "evil/infra"},
		{"a prefix of the repository", gitFor("acme/infr"), other, "acme/infr"},
		{"a longer name", gitFor("acme/infra2.git"), other, "acme/infra2"},
		{"a path before the repository", gitFor("x/acme/infra"), other, "x/acme/infra"},
		{"a path after the repository", gitFor("acme/infra/x"), other, "acme/infra/x"},
		{"the suffix in upper case", gitFor("acme/infra.GIT"), other, "acme/infra.GIT"},
		{"Git LFS of another repository", gitFor("acme/other.git/info/lfs"), other, "acme/other"},
		{"the longest path", gitFor(longest + ".git/info/lfs/"), other, longest},
		{"a parent part", gitFor("acme/other/../infra.git"), bad, ""},
		{"an encoded slash", gitFor("acme%2Finfra"), bad, ""},
		{"an encoded parent part", gitFor("acme/%2e%2e/acme/infra"), bad, ""},
		{"an empty part", gitFor("acme//infra"), bad, ""},
		{"a slash at the start", gitFor("/acme/infra"), bad, ""},
		{"two slashes at the end", gitFor("acme/infra//"), bad, ""},
		{"a line break", gitFor("acme/infra\nx"), bad, ""},
		{"a query", gitFor("acme/infra?x"), bad, ""},
		{"no owner", gitFor("infra"), bad, ""},
		{"the git token in the path", gitFor("acme/" + gitTestValue), bad, ""},
		{"the git token in upper case", gitFor("acme/x" + strings.ToUpper(gitTestValue)), bad, ""},
		{"the job token in the path", gitFor("acme/" + testToken + ".git"), bad, ""},
		{"a run variable in the path", gitFor("acme/x-hidden-value"), bad, ""},
		{"a run variable in upper case", gitFor("acme/HIDDEN-VALUE.git"), bad, ""},
		{"a run variable with the suffix", gitFor("acme/hidden.git"), bad, ""},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := testConfig(t, testTimeout)
			cfg.git = testGit(gitTestHost)
			cfg.git.hidden = hidden

			s, path := startTestHelper(t, cfg)

			want := gitTestAnswer

			var records []protocol.GitRefusal

			if tc.reason != "" {
				want = refusedLine(tc.reason)
				records = []protocol.GitRefusal{{Reason: tc.reason, Repository: tc.repo, Count: 1}}
			}

			if got := askGit(t, path, tc.req); got != want {
				t.Fatalf("the answer = %q, want %q", got, want)
			}

			checkDenials(t, denialsAfterClose(t, s), nil)

			if got := s.gitRefusals(); !slices.Equal(got, records) {
				t.Fatalf("refusals = %+v, want %+v", got, records)
			}
		})
	}
}

// TestHelperServerGitPathOfAnotherRequest proves which requests leave no
// refusal: a request for another host, and each request of a step with no git
// credential, get the answer with no credential. A refusal comes before the
// expiry check.
func TestHelperServerGitPathOfAnotherRequest(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name string
		cred gitCredential
		host string
		now  time.Time
		want string
		kept int
	}{
		{"another host", testGit(gitTestHost), "other.example.test", gitClock(), emptyAnswer, 0},
		{"no credential", noGit(), gitTestHost, gitClock(), emptyAnswer, 0},
		{
			"an expired credential", testGit(gitTestHost), gitTestHost, gitClock().Add(2 * time.Hour),
			refusedLine(protocol.GitRefusedRepository), 1,
		},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := testConfig(t, testTimeout)
			cfg.git = tc.cred
			cfg.now = func() time.Time { return tc.now }

			s, path := startTestHelper(t, cfg)

			req := gitFor("acme/other.git")
			req.Host = tc.host

			if got := askGit(t, path, req); got != tc.want {
				t.Fatalf("the answer = %q, want %q", got, tc.want)
			}

			if got := s.gitRefusals(); len(got) != tc.kept {
				t.Fatalf("refusals = %+v, want %d", got, tc.kept)
			}
		})
	}
}

// TestHelperServerPathOfARequest proves the check of the request line: an
// OpenTofu request has no path, and a git request has a path or the mark, not
// both. Such a line gets no answer and one denial.
//
// Removal test: remove the check of the path in parseRequest, and each row gets
// an answer.
func TestHelperServerPathOfARequest(t *testing.T) {
	t.Parallel()

	for name, line := range map[string]string{
		"a path of OpenTofu":   `{"kind":"opentofu","host":"` + testHost + `","path":"acme/infra"}`,
		"the mark of OpenTofu": `{"kind":"opentofu","host":"` + testHost + `","pathInvalid":true}`,
		"a path and the mark":  `{"kind":"git","host":"` + gitTestHost + `","path":"acme/infra","pathInvalid":true}`,
		"a path of two types":  `{"kind":"git","host":"` + gitTestHost + `","path":["acme/infra"]}`,
		"a line that is too long": `{"kind":"git","host":"` + gitTestHost + `","path":"acme/` +
			strings.Repeat("a", launcher.MaxHelperRequest) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := testConfig(t, testTimeout)
			cfg.git = testGit(gitTestHost)

			s, path := startTestHelper(t, cfg)
			c := dialHelper(t, path)
			sendAll(c, []byte(line+"\n"))

			if got := readReply(t, c); len(got) != 0 {
				t.Fatalf("the server sent %q, want no bytes", got)
			}

			checkDenials(t, denialsAfterClose(t, s), []protocol.HelperDenial{
				{Reason: protocol.HelperDeniedRequest, Count: 1},
			})
		})
	}
}

// TestHelperServerGitRefusalsAreBounded proves the limit of the records of one
// step: a step that asks for more repositories than protocol.MaxGitRefusals
// leaves that number of records. The last one counts the rest, so no refusal is
// lost. A repeated request adds to the count of its record.
//
// Removal test: remove the limit of refuseGit, and there are more records.
func TestHelperServerGitRefusalsAreBounded(t *testing.T) {
	t.Parallel()

	const asked = protocol.MaxGitRefusals + 4

	cfg := testConfig(t, testTimeout)
	cfg.git = testGit(gitTestHost)

	s, path := startTestHelper(t, cfg)

	for range 2 {
		for i := range asked {
			got := askGit(t, path, gitFor(fmt.Sprintf("acme/other-%d.git", i)))
			if got != refusedLine(protocol.GitRefusedRepository) {
				t.Fatalf("the answer %d = %q, want a refusal", i, got)
			}
		}
	}

	askGit(t, path, gitFor("ACME/Other-0"))

	records := s.gitRefusals()
	if len(records) != protocol.MaxGitRefusals {
		t.Fatalf("records = %d, want %d", len(records), protocol.MaxGitRefusals)
	}

	last := records[len(records)-1]
	if last.Reason != protocol.GitRefusedMore || last.Repository != "" || records[0].Count != 3 {
		t.Fatalf("first record = %+v and last record = %+v, want the count 3 and the reason %s", records[0], last,
			protocol.GitRefusedMore)
	}

	var total int64
	for _, g := range records {
		total += g.Count
	}

	if total != 2*asked+1 {
		t.Fatalf("the records count %d refusals, want %d", total, 2*asked+1)
	}

	// A count at the limit stays there.
	s.refusals[0].Count = protocol.MaxGitRefusalCount
	askGit(t, path, gitFor("acme/other-0"))

	if got := s.gitRefusals()[0].Count; got != protocol.MaxGitRefusalCount {
		t.Fatalf("count = %d, want %d", got, protocol.MaxGitRefusalCount)
	}
}
