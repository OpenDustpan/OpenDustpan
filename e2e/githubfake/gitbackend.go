package githubfake

import (
	"bufio"
	"bytes"
	"io"
	"maps"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// GitBackend serves the bare repositories under Root with "git http-backend", so that a
// client talks to git itself. It runs the program for one request, as a CGI program: the request goes
// in through the environment and the input, and the output is the header and the
// body of the answer.
type GitBackend struct {
	// Root is the directory of the repositories.
	Root string
}

// ServeHTTP implements http.Handler.
func (b GitBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer

	cmd := exec.CommandContext(r.Context(), "git", "http-backend")
	cmd.Stdin = r.Body
	cmd.Stdout = &out
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_PROJECT_ROOT="+b.Root, "GIT_HTTP_EXPORT_ALL=1", "GATEWAY_INTERFACE=CGI/1.1",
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
