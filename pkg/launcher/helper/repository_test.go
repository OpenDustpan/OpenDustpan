package helper_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/helper"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestRepositoryOf sends paths straight to the check of the path of a git
// request. Each path that needs a change to be a repository path is refused.
//
// Removal test: remove a check of ValidRepository or of RepositoryOf, and the
// rows of that check give a repository.
func TestRepositoryOf(t *testing.T) {
	t.Parallel()

	longest := "acme/" + strings.Repeat("a", helper.MaxRepository-len("acme/"))

	for path, want := range map[string]string{
		"acme/infra":                    "acme/infra",
		"acme/infra/":                   "acme/infra",
		"acme/infra.git":                "acme/infra",
		"acme/infra.git/":               "acme/infra",
		"acme/infra.git/info/lfs":       "acme/infra",
		"acme/infra.git/info/lfs/":      "acme/infra",
		"Acme/Infra.git":                "Acme/Infra",
		"group/sub/infra.git":           "group/sub/infra",
		"acme/.github":                  "acme/.github",
		"acme/infra/info/lfs":           "acme/infra/info/lfs",
		"acme/infra.GIT":                "acme/infra.GIT",
		"acme/infra.git.git":            "acme/infra.git",
		"acme/infra.git/info/refs":      "acme/infra.git/info/refs",
		longest:                         longest,
		longest + ".git/info/lfs/":      longest,
		"acme/infra.git/info/lfs/locks": "acme/infra.git/info/lfs/locks",
	} {
		if got, ok := helper.RepositoryOf(path); !ok || got != want {
			t.Errorf("RepositoryOf(%.40q) = %.40q, %v; want %.40q", path, got, ok, want)
		}
	}

	for _, path := range []string{
		"", "/", "//", "infra", "infra.git", ".git", "acme/", "acme/.git", "/acme/infra", "acme//infra",
		"acme/infra//", "acme/infra.git//", "../infra", "acme/..", "acme/.", "./infra", "acme/../acme/infra",
		"acme/other/../infra.git", "acme%2Finfra", "acme/infra%2egit", "acme/infra%00", "acme/%2e%2e/infra",
		"acme/infra?x=1", "acme/infra#x", "acme\\infra", "acme/infra ", " acme/infra", "acme/in fra",
		"acme/infra\n", "acme/infra\r", "acme/infra\x00", "acme/infra\nhost=evil.test", "acme/infra:x", "a@b/infra",
		"https://git.example.test/acme/infra", "acme/\u0456nfra", "acme/in\u017fra", "acme/*", longest + "a",
	} {
		if got, ok := helper.RepositoryOf(path); ok || got != "" {
			t.Errorf("RepositoryOf(%.40q) = %.40q, %v; want a refusal", path, got, ok)
		}
	}
}

// TestSameRepository proves the comparison on its own: it ignores the case of
// ASCII letters only, and no value that is not a repository is the same as
// another one.
//
// Removal test: remove the checks of SameRepository, and the rows of two equal
// values that are not a repository are the same.
func TestSameRepository(t *testing.T) {
	t.Parallel()

	rows := []struct {
		a, b string
		want bool
	}{
		{"acme/infra", "acme/infra", true},
		{"acme/infra", "ACME/Infra", true},
		{"acme/infra", "acme/infra2", false},
		{"acme/infra", "acme2/infra", false},
		{"acme/infra", "x/acme/infra", false},
		{"acme/infra", "acme/infra.git", false},
		{"", "", false},
		{"infra", "infra", false},
		{"acme/..", "acme/..", false},
		{"acme/kit", "acme/\u212ait", false},
		{"acme/\u212ait", "acme/\u212ait", false},
	}

	for _, tc := range rows {
		if got := helper.SameRepository(tc.a, tc.b); got != tc.want {
			t.Errorf("SameRepository(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// gitRun is what one run of the git helper sent and printed.
type gitRun struct {
	line, out string
}

// gitGet runs "get" of the git helper with the input stdin against a launcher
// that answers answer. It returns the request line that the launcher got and the
// output of the helper, and the error of the helper.
func gitGet(t *testing.T, stdin, answer string) (gitRun, error) {
	t.Helper()

	client, server := net.Pipe()
	lines := make(chan string, 1)

	go func() {
		buf := make([]byte, launcher.MaxHelperRequest+1)

		n, readErr := server.Read(buf)
		if readErr != nil {
			t.Errorf("read the request: %v", readErr)
		}

		lines <- string(buf[:n])

		if _, writeErr := io.WriteString(server, answer); writeErr != nil {
			t.Errorf("write the answer: %v", writeErr)
		}

		if closeErr := server.Close(); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	}()

	var out bytes.Buffer

	err := helper.Run(t.Context(), &helper.Call{
		Mode: launcher.ModeGitHelper, Args: []string{"get"}, Stdin: strings.NewReader(stdin), Stdout: &out,
		Socket: filepath.Join(t.TempDir(), launcher.SocketHelper),
		Dial:   func(context.Context, string) (net.Conn, error) { return client, nil },
	})

	return gitRun{line: <-lines, out: out.String()}, err
}

// TestGitHelperSendsThePath proves what the helper program sends for the path
// of git: a repository path as it is, nothing for no path, and only a mark for
// a path that is not valid. Each request fits in one request line, so that the
// launcher can refuse and record a path of any length.
//
// Removal test: remove the check of gitRequest, and the rows of a path that is
// not valid send the path.
func TestGitHelperSendsThePath(t *testing.T) {
	t.Parallel()

	host := strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("b", 61) + ":65535"
	longest := "acme/" + strings.Repeat("a", helper.MaxRepository-len("acme/")) + ".git/info/lfs/"

	rows := []struct {
		name  string
		lines string
		path  string
		bad   bool
	}{
		{"a repository", "path=acme/infra.git\n", "acme/infra.git", false},
		{"upper case", "path=Acme/Infra.git\n", "Acme/Infra.git", false},
		{"the longest path", "path=" + longest + "\n", longest, false},
		{"no path", "", "", false},
		{"an empty path", "path=\n", "", false},
		{"a parent part", "path=acme/../infra\n", "", true},
		{"a percent sign", "path=acme%2finfra\n", "", true},
		{"a control character", "path=acme/in\x1b[2Jfra\n", "", true},
		{"a path of 32 KiB", "path=acme/" + strings.Repeat("a", 32<<10) + "\n", "", true},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			run, err := gitGet(t, "protocol=https\nhost="+host+"\n"+tc.lines, "{}\n")
			if err != nil {
				t.Fatalf("helper = %v, want no error", err)
			}

			if len(run.line) > launcher.MaxHelperRequest {
				t.Fatalf("the request has %d bytes, want at most %d", len(run.line), launcher.MaxHelperRequest)
			}

			var req helper.Request
			if err = json.Unmarshal([]byte(run.line), &req); err != nil {
				t.Fatalf("decode the request %q: %v", run.line, err)
			}

			want := helper.Request{Kind: helper.KindGit, Host: host, Path: tc.path, PathInvalid: tc.bad}
			if req != want {
				t.Fatalf("request = %.200q, want path %.40q and pathInvalid %v", run.line, tc.path, tc.bad)
			}
		})
	}
}

// TestGitHelperRefused proves that a refusal of the launcher ends the helper
// with an error that says what to do, and with no output, also when the answer
// holds a token. The error holds no path and no text of the answer.
//
// Removal test: remove the check of the refusal in git, and the helper prints
// the token of the hostile answer.
func TestGitHelperRefused(t *testing.T) {
	t.Parallel()

	const stdin = "protocol=https\nhost=git.example.test\npath=acme/canary.git\n"

	for reason, want := range map[protocol.GitRefusedReason]string{
		protocol.GitRefusedNoPath:     "git config --global credential.https://git.example.test.useHttpPath true",
		protocol.GitRefusedPath:       "https://git.example.test/owner/name.git",
		protocol.GitRefusedRepository: "only the repository of the job",
		protocol.GitRefusedMore:       "refused",
		"evil\nhost=evil.test":        "refused",
	} {
		answer, err := json.Marshal(helper.Answer{Token: sampleAnswer, Username: "u", Refused: reason})
		if err != nil {
			t.Fatalf("encode the answer: %v", err)
		}

		run, err := gitGet(t, stdin, string(answer))
		if !errors.Is(err, helper.ErrRefused) || run.out != "" {
			t.Fatalf("%q: helper = %q, %v; want no output and ErrRefused", reason, run.out, err)
		}

		text := fmt.Sprint(err)

		if !strings.Contains(text, want) {
			t.Errorf("%q: error = %q, want %q", reason, err, want)
		}

		for _, bad := range []string{"canary", "evil", sampleAnswer, "\n"} {
			if strings.Contains(text, bad) {
				t.Errorf("%q: the error %q holds %q", reason, err, bad)
			}
		}
	}
}
