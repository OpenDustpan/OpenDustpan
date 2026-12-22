package githubfake

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// gitUser is the user name of a token in the Basic authentication of the git protocol.
const gitUser = "x-access-token"

// ServeGit makes the fake serve the git protocol of the repository fullName, which
// AddRepo made, from the bare repository root/fullName.git on the disk. The
// program "git http-backend" answers, so a client talks to git itself. The commits
// of the repository on the disk are not the ones of the REST calls: the fake makes
// IDs of its own for those.
func (f *Fake) ServeGit(fullName, root string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if _, found := f.repos[fullName]; !found {
		return fmt.Errorf("%w: %s", ErrNoRepo, fullName)
	}

	f.gitRoots[fullName] = root

	return nil
}

// serveGit answers a request of the git protocol. It needs an installation token
// with the permission to read the repository.
func (f *Fake) serveGit(w http.ResponseWriter, r *http.Request) {
	name, isRepo := strings.CutSuffix(r.PathValue("repo"), ".git")
	fullName := r.PathValue("owner") + "/" + name

	user, token, _ := r.BasicAuth()
	t := f.tokens[token]

	if user != gitUser || t == nil || t.revoked || !t.expires.After(f.peek()) || f.faults.refuseAll {
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		w.WriteHeader(http.StatusUnauthorized)

		return
	}

	root, found := f.gitRoots[fullName]
	if !isRepo || !found || !f.reaches(t, fullName, "contents", levelNameRead) {
		w.WriteHeader(http.StatusNotFound)

		return
	}

	runGit(w, r, root)
}

// runGit runs "git http-backend" for one request, as a CGI program: the request goes
// in through the environment and the input, and the output is the header and the
// body of the answer.
func runGit(w http.ResponseWriter, r *http.Request, root string) {
	var out bytes.Buffer

	cmd := exec.CommandContext(r.Context(), "git", "http-backend")
	cmd.Stdin = r.Body
	cmd.Stdout = &out
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_PROJECT_ROOT="+root, "GIT_HTTP_EXPORT_ALL=1", "GATEWAY_INTERFACE=CGI/1.1",
		"REQUEST_METHOD="+r.Method, "PATH_INFO="+r.URL.Path, "QUERY_STRING="+r.URL.RawQuery,
		"CONTENT_TYPE="+r.Header.Get("Content-Type"), "CONTENT_LENGTH="+strconv.FormatInt(r.ContentLength, 10),
		"HTTP_GIT_PROTOCOL="+r.Header.Get("Git-Protocol"), "REMOTE_ADDR=127.0.0.1",
	)

	// git ends with an error status after a refusal that it wrote to the answer, so
	// only a program with no output is a fault.
	if err := cmd.Run(); err != nil && out.Len() == 0 {
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	answer := bufio.NewReader(&out)

	header, err := textproto.NewReader(answer).ReadMIMEHeader()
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

	if _, err = io.Copy(w, answer); err != nil {
		return // The client closed its connection.
	}
}
