package gitwire_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/gitwire"
)

// gitHost is a repository behind the smart HTTP server of git itself, "git
// http-backend", so that the tests check the client against the reference
// server and not only against a fake.
type gitHost struct {
	server *httptest.Server
	root   string
	format gitwire.ObjectFormat
	// head is the commit of the branch, and first is its parent.
	head  string
	first string
	// backend makes the command of "git http-backend" for one request. It
	// ends with the test.
	backend func() *exec.Cmd
}

// newGitHost makes the repository acme/infra.git with two commits, with the
// objects of format, and serves it. It skips the test on a machine with no
// git.
func newGitHost(t *testing.T, format gitwire.ObjectFormat) *gitHost {
	t.Helper()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git program on this machine")
	}

	h := &gitHost{server: nil, root: t.TempDir(), format: format, head: "", first: "", backend: nil}
	h.backend = func() *exec.Cmd { return exec.CommandContext(t.Context(), "git", "http-backend") }
	work := filepath.Join(h.root, "work")
	owner := filepath.Join(h.root, "acme")

	writeFile(t, filepath.Join(work, "main.tf"), "resource \"null_resource\" \"a\" {}\n")
	writeFile(t, filepath.Join(work, "modules", "net", "vpc.tf"), strings.Repeat("# network\n", 4000))
	h.git(t, exec.CommandContext(t.Context(), "git", "init", "--quiet", "--initial-branch=main", "."), work, nil)
	h.git(t, exec.CommandContext(t.Context(), "git", "add", "."), work, nil)
	h.git(t, exec.CommandContext(t.Context(), "git", "commit", "--quiet", "-m", "first"), work, nil)
	h.first = strings.TrimSpace(h.git(t, exec.CommandContext(t.Context(), "git", "rev-parse", "HEAD"), work, nil))

	writeFile(t, filepath.Join(work, "main.tf"), "resource \"null_resource\" \"b\" {}\n")
	writeFile(t, filepath.Join(work, "random.bin"), string(pseudoRandom(300_000)))
	h.git(t, exec.CommandContext(t.Context(), "git", "add", "."), work, nil)
	h.git(t, exec.CommandContext(t.Context(), "git", "commit", "--quiet", "-m", "second"), work, nil)
	h.head = strings.TrimSpace(h.git(t, exec.CommandContext(t.Context(), "git", "rev-parse", "HEAD"), work, nil))

	if err := os.MkdirAll(owner, 0o700); err != nil {
		t.Fatal(err)
	}

	h.git(t, exec.CommandContext(t.Context(), "git", "clone", "--quiet", "--bare", "../work", "infra.git"), owner, nil)

	h.server = httptest.NewTLSServer(h)
	t.Cleanup(h.server.Close)

	return h
}

// ServeHTTP runs "git http-backend" for one request, as a CGI program: the
// request goes in through the environment and the input, and the output is
// the header and the body of the answer.
func (h *gitHost) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	var out bytes.Buffer

	cmd := h.backend()
	cmd.Stdin = req.Body
	cmd.Stdout = &out
	cmd.Env = append(h.gitEnv(),
		"GIT_PROJECT_ROOT="+h.root, "GIT_HTTP_EXPORT_ALL=1", "GATEWAY_INTERFACE=CGI/1.1",
		"REQUEST_METHOD="+req.Method, "PATH_INFO="+req.URL.Path, "QUERY_STRING="+req.URL.RawQuery,
		"CONTENT_TYPE="+req.Header.Get("Content-Type"), "CONTENT_LENGTH="+strconv.FormatInt(req.ContentLength, 10),
		"HTTP_GIT_PROTOCOL="+req.Header.Get("Git-Protocol"), "REMOTE_ADDR=127.0.0.1",
	)

	// git http-backend ends with an error status after it sent an error
	// line of the protocol, so an answer counts also then.
	if err := cmd.Run(); err != nil && out.Len() == 0 {
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	// A blank line ends the header of a CGI answer.
	head, body, _ := bytes.Cut(out.Bytes(), []byte("\r\n\r\n"))

	header, err := textproto.NewReader(bufio.NewReader(io.MultiReader(bytes.NewReader(head),
		strings.NewReader("\r\n\r\n")))).ReadMIMEHeader()
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)

		return
	}

	status := http.StatusOK

	// The header Status of a CGI answer starts with the status code.
	if code, _, _ := strings.Cut(header.Get("Status"), " "); code != "" {
		if status, err = strconv.Atoi(code); err != nil {
			status = http.StatusBadGateway
		}
	}

	header.Del("Status")
	maps.Copy(w.Header(), header)
	w.WriteHeader(status)

	if _, err = w.Write(body); err != nil {
		return
	}
}

// gitEnv returns the environment of a git program of a test: a fixed
// identity, no configuration of the machine, and the object format of h for
// a new repository.
func (h *gitHost) gitEnv() []string {
	return append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_DEFAULT_HASH="+string(h.format),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
	)
}

// git runs the git command cmd in dir with the input stdin, and returns its
// output. Each command has fixed arguments: the values of a test go in
// through the directory, the environment and the input.
func (h *gitHost) git(t *testing.T, cmd *exec.Cmd, dir string, stdin []byte) string {
	t.Helper()

	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Env = h.gitEnv()

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(cmd.Args, " "), err, out)
	}

	return string(out)
}

// pseudoRandom returns n bytes that do not compress, the same on each run.
func pseudoRandom(n int) []byte {
	out := make([]byte, 0, n+sha256.Size)
	block := sha256.Sum256([]byte("seed"))

	for len(out) < n {
		out = append(out, block[:]...)
		block = sha256.Sum256(block[:])
	}

	return out[:n]
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newClient(t *testing.T, hc *http.Client) *gitwire.Client {
	t.Helper()

	c, err := gitwire.NewClient(hc, 0)
	if err != nil {
		t.Fatal(err)
	}

	return c
}

// TestFetchFromGit fetches one commit from git http-backend, in each object
// format, and gives the pack to git: git must index it, and the result must
// hold the commit with every tree and blob, and no parent.
func TestFetchFromGit(t *testing.T) {
	t.Parallel()

	for _, format := range []gitwire.ObjectFormat{gitwire.SHA1, gitwire.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			t.Parallel()

			host := newGitHost(t, format)

			for _, commit := range []string{host.head, host.first} {
				files := host.checkPack(t, host.fetch(t, commit), commit)
				if !strings.Contains(files, "modules/net/vpc.tf") ||
					strings.Contains(files, "random.bin") != (commit == host.head) {
					t.Fatalf("the tree of %s holds:\n%s", commit, files)
				}
			}
		})
	}
}

// fetch fetches commit from the host, checks the result against the bytes
// that the writer got, and returns the pack.
func (h *gitHost) fetch(t *testing.T, commit string) []byte {
	t.Helper()

	var pack bytes.Buffer

	res, err := newClient(t, h.server.Client()).Fetch(t.Context(), gitwire.Request{
		Repository: h.server.URL + "/acme/infra.git",
		Commit:     commit,
		Format:     h.format,
		Credential: nil,
		MaxPack:    64 << 20,
	}, &pack)
	if err != nil {
		t.Fatalf("Fetch %s = %v", commit, err)
	}

	sum := sha256.Sum256(pack.Bytes())
	if res.Size != int64(pack.Len()) || res.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("Fetch = size %d hash %s; the writer got %d bytes with the hash %x", res.Size, res.SHA256,
			pack.Len(), sum)
	}

	return pack.Bytes()
}

// checkPack indexes pack in a new repository with git, and checks that the
// repository holds commit, complete, with no other commit. It returns the
// names of the files of the commit.
func (h *gitHost) checkPack(t *testing.T, pack []byte, commit string) string {
	t.Helper()

	dir := t.TempDir()
	h.git(t, exec.CommandContext(t.Context(), "git", "init", "--quiet", "--bare", "."), dir, nil)

	// The pack is shallow: tell git that the commit has no parent here.
	// Then git checks each object, and every object that the commit
	// reaches must be there.
	writeFile(t, filepath.Join(dir, "shallow"), commit+"\n")
	h.git(t, exec.CommandContext(t.Context(), "git", "index-pack", "--stdin", "--fsck-objects"), dir, pack)
	h.git(t, exec.CommandContext(t.Context(), "git", "update-ref", "--stdin"), dir,
		[]byte("create refs/heads/main "+commit+"\n"))
	h.git(t, exec.CommandContext(t.Context(), "git", "fsck", "--strict", "--full"), dir, nil)

	commits := strings.Fields(h.git(t, exec.CommandContext(t.Context(), "git", "rev-list", "main"), dir, nil))
	if len(commits) != 1 || commits[0] != commit {
		t.Fatalf("the pack holds the commits %v, want only %s", commits, commit)
	}

	return h.git(t, exec.CommandContext(t.Context(), "git", "ls-tree", "-r", "--name-only", "main"), dir, nil)
}

// TestFetchUnknownCommitFromGit asks git http-backend for a commit that the
// repository does not have. The refusal of git is ErrRemote.
func TestFetchUnknownCommitFromGit(t *testing.T) {
	t.Parallel()

	host := newGitHost(t, gitwire.SHA1)

	_, err := newClient(t, host.server.Client()).Fetch(t.Context(), gitwire.Request{
		Repository: host.server.URL + "/acme/infra.git",
		Commit:     strings.Repeat("1", 40),
		Format:     gitwire.SHA1,
		Credential: nil,
		MaxPack:    1 << 20,
	}, &bytes.Buffer{})
	if !errors.Is(err, gitwire.ErrRemote) {
		t.Fatalf("Fetch of an unknown commit = %v, want ErrRemote", err)
	}
}

// TestFetchWrongFormatFromGit asks a SHA-1 repository for a SHA-256 commit.
func TestFetchWrongFormatFromGit(t *testing.T) {
	t.Parallel()

	host := newGitHost(t, gitwire.SHA1)

	_, err := newClient(t, host.server.Client()).Fetch(t.Context(), gitwire.Request{
		Repository: host.server.URL + "/acme/infra.git",
		Commit:     strings.Repeat("1", 64),
		Format:     gitwire.SHA256,
		Credential: nil,
		MaxPack:    1 << 20,
	}, &bytes.Buffer{})
	if !errors.Is(err, gitwire.ErrUnsupported) {
		t.Fatalf("Fetch with another object format = %v, want ErrUnsupported", err)
	}
}

// TestFetchMissingRepositoryFromGit asks git http-backend for a repository
// that does not exist.
func TestFetchMissingRepositoryFromGit(t *testing.T) {
	t.Parallel()

	host := newGitHost(t, gitwire.SHA1)

	_, err := newClient(t, host.server.Client()).Fetch(t.Context(), gitwire.Request{
		Repository: host.server.URL + "/acme/none.git",
		Commit:     host.head,
		Format:     gitwire.SHA1,
		Credential: nil,
		MaxPack:    1 << 20,
	}, &bytes.Buffer{})

	var status *gitwire.StatusError
	if !errors.As(err, &status) || status.Code != http.StatusNotFound {
		t.Fatalf("Fetch of a missing repository = %v, want the status 404", err)
	}
}
