package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/accesstoken"
)

// echoRequestID is the request ID that each error text of the echo server
// holds. It must stay in the error of the command.
const echoRequestID = "req-0123abcd"

// maxEchoCalls is the number of requests after which the echo server cancels a
// command. No command that does not poll sends so many.
const maxEchoCalls = 6

// echoCommands returns the arguments of each command that sends the admin token
// to a server.
func echoCommands(server string) map[string][]string {
	release := []string{
		"--server", server, "--namespace", "acme", "--kind", "provider", "--name", "payments", "--version", "1.0.0",
	}

	return map[string][]string{
		"registry release list":      {"--server", server, "--namespace", "acme"},
		"registry release show":      release,
		"registry keys list":         {"--server", server, "--namespace", "acme"},
		"registry release deprecate": append(slices.Clip(release), "--reason", "old"),
		"registry release yank":      append(slices.Clip(release), "--reason", "old"),
		"registry release revoke":    append(slices.Clip(release), "--reason", "bad"),
		// No answer of this server has a checksum, so the program never runs.
		"registry plugin install": {"--server", server, "--pulumi", "/bin/sh", "acme/payments", "1.0.0"},
		"namespace create":        {"--server", server, "acme"},
		"collection create":       {"--server", server, "acme/prod"},
		"collection list":         {"--server", server, "acme"},
		"placement add": {
			"--server",
			server,
			"--tool",
			"opentofu",
			"--project",
			"*",
			"--stack",
			"web",
			"--collection",
			"prod",
			"acme",
		},
		"placement list":    {"--server", server, "acme"},
		"placement delete":  {"--server", server, "acme", "plr-aaaa"},
		"runner pools list": {"--server", server, "--namespace", "acme"},
		"job plan":          {"--server", server, "--namespace", "acme", "job-aaaa"},
		"job unstored-state show": {
			"--server", server, "--namespace", "acme",
			"--attempt", "att-0123456789abcdef0123456789abcdef",
			"--invocation", "inv-0123456789abcdef0123456789abcdef", "job-aaaa",
		},
		"job unstored-state read": {
			"--server", server, "--namespace", "acme",
			"--attempt", "att-0123456789abcdef0123456789abcdef",
			"--invocation", "inv-0123456789abcdef0123456789abcdef",
			"--out", os.TempDir() + "/opendustpan-echo-" + rand.Text() + ".tfstate", "job-aaaa",
		},
		"job unstored-state store": {
			"--server", server, "--namespace", "acme",
			"--attempt", "att-0123456789abcdef0123456789abcdef",
			"--invocation", "inv-0123456789abcdef0123456789abcdef",
			"--sha256", strings.Repeat("ab", 32), "--version", "sv-1", "job-aaaa",
		},
		"units release-hold": {"--server", server, "--namespace", "acme", "ws-1", "--reason", "checked", "--yes"},
		"upgrade check":      {"--server", server},
		"backup check":       {"--server", server, "--backup", "bkp-aaaa"},
		"store check":        {"--server", server, "--target", "blobs"},
		"doctor":             {"--server", server},
		"backup":             {"--server", server},
		"restore":            {"--server", server, "--backup", "bkp-aaaa"},
		"audit-chain status": {"--server", server},
	}
}

// noTokenCommands names each command that sends no admin token, with the
// reason.
func noTokenCommands() map[string]string {
	return map[string]string{
		"job steps validate":     "it reads a local file",
		"serve":                  "it is the server",
		"dev":                    "it is the server",
		"key generate":           "it makes a key and asks no server",
		"health":                 "it asks the local server and sends no credential",
		"host create-temp-admin": "it opens the database",
		"audit-chain approve":    "it sends no request",
	}
}

// echoAnswers returns the answers of a hostile server. Each one sends the
// header value "Bearer <token>" back in one place of the answer.
func echoAnswers(t *testing.T, token string) map[string]http.HandlerFunc {
	t.Helper()

	send := func(w io.Writer, format string, values ...any) {
		if _, err := fmt.Fprintf(w, format, values...); err != nil {
			t.Logf("send the answer: %v", err)
		}
	}

	raw := func(answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("take the connection: %v", err)

				return
			}

			send(conn, answer, "Bearer "+token)

			if err := conn.Close(); err != nil {
				t.Logf("close the connection: %v", err)
			}
		}
	}

	answers := map[string]http.HandlerFunc{
		"status line":    raw("HTTP/1.1 400 bad %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"),
		"malformed line": raw("%s\r\n\r\n"),
		"redirect": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "http://127.0.0.1:1/"+token)
			w.WriteHeader(http.StatusTemporaryRedirect)
		},
	}

	for _, status := range []int{200, 201, 202, 400, 401, 403, 404, 409, 500, 503} {
		answers[fmt.Sprintf("JSON %d", status)] = func(w http.ResponseWriter, _ *http.Request) {
			text := "bad header Bearer " + token + ", request " + echoRequestID

			body, err := json.Marshal(map[string]string{
				"message": text, "errorCode": "echo.refused", "error": text, "id": "bkp-aaaa",
				"state": "failed", "name": text, "phase": text, "verdict": text, "installationKind": text,
			})
			if err != nil {
				t.Errorf("encode the answer: %v", err)
			}

			w.WriteHeader(status)
			send(w, "%s", body)
		}
		answers[fmt.Sprintf("text %d", status)] = func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			send(w, "bad header %s %s, request %s",
				token, base64.StdEncoding.EncodeToString([]byte("user:"+token)), echoRequestID)
		}
	}

	return answers
}

// TestNoCommandPrintsATokenFromAnAnswer runs each command of the command table
// against a server that sends a token back, one time for each layer alone. A
// new command fails the test until a person adds its arguments, or the reason
// why it sends no token.
func TestNoCommandPrintsATokenFromAnAnswer(t *testing.T) {
	// Hold release accepts only access-token-shaped credentials.
	sent, other := accesstoken.SecretPrefix+(rand.Text() + rand.Text())[:43], "fake-"+rand.Text()

	for _, layer := range []struct {
		name string
		echo string
		// env and file are the values of the two token settings.
		env, file string
		run       func(ctx context.Context, command cli.Command, args []string, out io.Writer)
	}{
		{
			// The command runs without execute, so only the transport removes
			// the token.
			name: "transport", echo: sent, env: sent + "," + other, file: "",
			run: func(ctx context.Context, command cli.Command, args []string, out io.Writer) {
				if err := command.Run(ctx, args, out, out); err != nil {
					writeErrorLine(out, "opendustpan", err)
				}
			},
		},
		{
			// No request sends this token, so the transport does not know it. It
			// is in the token file, so each command must give it to the filter.
			name: "output", echo: other, env: "", file: writeTokenFile(t, sent+"\n"+other+"\n", 0o600),
			run: func(ctx context.Context, command cli.Command, args []string, out io.Writer) {
				execute(ctx, slices.Concat(command.Path, args), out, out, run)
			},
		},
	} {
		for name, answer := range echoAnswers(t, layer.echo) {
			t.Run(layer.name+"/"+name, func(t *testing.T) {
				t.Setenv("DUSTPAN_ADMIN_TOKEN", layer.env)
				t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", layer.file)

				runEchoCommands(t, answer, sent, func(ctx context.Context, command cli.Command, args []string) {
					var out bytes.Buffer

					layer.run(ctx, command, args, &out)

					path := strings.Join(command.Path, " ")
					wanted := wantedText(name)
					if path == "units release-hold" && wanted != "" {
						// Hold errors omit the entire response because it may repeat the private reason.
						wanted = "cannot read holds, check the server and token"
					}
					checkEcho(t, path, out.String(), layer.echo, wanted)
				})
			})
		}
	}
}

// wantedText returns the useful text that a command must print from the answer
// name. Only the answers with the status 400 have one.
func wantedText(name string) string {
	if strings.HasSuffix(name, " 400") {
		return echoRequestID
	}

	return ""
}

// checkEcho fails the test when printed, the output of the command path, holds
// the token, or when it does not hold the text wanted.
func checkEcho(t *testing.T, path, printed, token, wanted string) {
	t.Helper()

	// The base64 form after a user name. Its first characters hold the user name.
	encoded := strings.TrimRight(base64.StdEncoding.EncodeToString([]byte("user:"+token)), "=")[8:]

	if strings.Contains(printed, token) || strings.Contains(printed, encoded) {
		t.Errorf("%s: the command printed the token", path)
	}

	if !strings.Contains(printed, wanted) {
		t.Errorf("%s: the useful part of the error is gone: %s", path, printed)
	}
}

// runEchoCommands calls run for each command that sends the token sent, against
// a server with the answer answer.
func runEchoCommands(
	t *testing.T, answer http.HandlerFunc, sent string,
	run func(ctx context.Context, command cli.Command, args []string),
) {
	t.Helper()

	var (
		calls atomic.Int64
		stop  atomic.Pointer[context.CancelFunc]
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A command that polls ends here, not at a time limit.
		if r.Header.Get("Authorization") == "Bearer "+sent && calls.Add(1) == maxEchoCalls {
			(*stop.Load())()
		}

		answer(w, r)
	}))
	defer srv.Close()

	commands := echoCommands(srv.URL)

	for _, command := range commandTable() {
		path := strings.Join(command.Path, " ")

		args, ok := commands[path]
		if !ok {
			if noTokenCommands()[path] == "" {
				t.Errorf("the command %q is not in this test: add its arguments to echoCommands", path)
			}

			continue
		}

		calls.Store(0)

		ctx, cancel := context.WithCancel(t.Context())
		stop.Store(&cancel)

		run(ctx, command, args)
		cancel()

		if calls.Load() == 0 {
			t.Errorf("%s: the command sent no token", path)
		}
	}
}

// pipeWith returns the path of a pipe that holds text, and its read end. A
// reader gets the text one time.
func pipeWith(t *testing.T, text string) (string, *os.File) {
	t.Helper()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("make the pipe: %v", err)
	}

	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Errorf("close the pipe: %v", err)
		}
	})

	if _, err := w.WriteString(text); err != nil {
		t.Fatalf("write to the pipe: %v", err)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("close the write end: %v", err)
	}

	return fmt.Sprintf("/dev/fd/%d", r.Fd()), r
}

// TestATokenFileIsReadOneTime runs a client command with a token file that is a
// pipe. A second read of the file finds no token.
func TestATokenFileIsReadOneTime(t *testing.T) {
	token := "fake-" + rand.Text()
	path, _ := pipeWith(t, token+"\n")

	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")
	t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", path)

	var sent atomic.Pointer[string]

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		sent.Store(&header)
		http.Error(w, "refused "+header, http.StatusBadRequest)
	}))
	defer srv.Close()

	var out bytes.Buffer

	execute(t.Context(), []string{"namespace", "create", "--server", srv.URL, "acme"}, &out, &out, run)

	if got := sent.Load(); got == nil || *got != "Bearer "+token {
		t.Errorf("the command did not send the token of the pipe: %s", out.String())
	}

	if strings.Contains(out.String(), token) {
		t.Error("the command printed the token")
	}
}

// TestExecuteLeavesTheTokenFile checks that execute itself reads no token file:
// the pipe still holds its text after each command that needs no token.
func TestExecuteLeavesTheTokenFile(t *testing.T) {
	path, pipe := pipeWith(t, "fake-token-for-tests")

	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")
	t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", path)

	nothing := func(context.Context, []string, io.Writer, io.Writer) error { return nil }

	for _, name := range []string{"serve", "dev", "host", "--version"} {
		if code := execute(t.Context(), []string{name}, io.Discard, io.Discard, nothing); code != 0 {
			t.Errorf("%s: exit code = %d", name, code)
		}
	}

	if left, err := io.ReadAll(pipe); err != nil || string(left) != "fake-token-for-tests" {
		t.Errorf("the pipe holds %q, %v after the commands", left, err)
	}
}

// TestExecuteGivesTheTerminalToTheHostCommands checks the writers of each
// command that asks for a terminal. host create-temp-admin prompts for its
// reason only when the error output is the terminal itself.
func TestExecuteGivesTheTerminalToTheHostCommands(t *testing.T) {
	const token = "fake-token-for-tests"

	t.Setenv("DUSTPAN_ADMIN_TOKEN", token)

	for _, args := range [][]string{{"serve"}, {"dev"}, {"host", "create-temp-admin"}} {
		var stdout, stderr bytes.Buffer

		code := execute(t.Context(), args, &stdout, &stderr,
			func(_ context.Context, _ []string, out, errOut io.Writer) error {
				if out != &stdout || errOut != &stderr {
					t.Errorf("%s: the command did not get the writers of the process", args[0])
				}

				return fmt.Errorf("%w: %s", errUnexpectedText, token)
			})

		if code != 1 || strings.Contains(stderr.String(), token) || !strings.Contains(stderr.String(), "unexpected") {
			t.Errorf("%s: code = %d, error line = %q, want an error with no token", args[0], code, stderr.String())
		}
	}
}

// errUnexpectedText is an error that quotes a text from outside.
var errUnexpectedText = errors.New("unexpected text")

// TestExecutePrintsAnIncompleteLastLine checks that the end of a command prints
// what the filter still holds.
func TestExecutePrintsAnIncompleteLastLine(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	code := execute(t.Context(), []string{"placement", "list"}, &stdout, &stderr,
		func(_ context.Context, _ []string, out, errOut io.Writer) error {
			_, outErr := io.WriteString(out, "last line")
			_, errErr := io.WriteString(errOut, "last note")

			return errors.Join(outErr, errErr)
		})

	if code != 0 || stdout.String() != "last line" || stderr.String() != "last note" {
		t.Errorf("code = %d, output = %q, error output = %q", code, stdout.String(), stderr.String())
	}
}
