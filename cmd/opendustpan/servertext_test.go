package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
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
		"registry release deprecate": append(release[:len(release):len(release)], "--reason", "old"),
		"registry release yank":      append(release[:len(release):len(release)], "--reason", "old"),
		"registry release revoke":    append(release[:len(release):len(release)], "--reason", "bad"),
		"namespace create":           {"--server", server, "acme"},
		"collection create":          {"--server", server, "acme/prod"},
		"collection list":            {"--server", server, "acme"},
		"placement add": {
			"--server", server, "--tool", "opentofu", "--project", "*", "--stack", "web", "--collection", "prod", "acme",
		},
		"placement list":     {"--server", server, "acme"},
		"placement delete":   {"--server", server, "acme", "plr-aaaa"},
		"runner pools list":  {"--server", server, "--namespace", "acme"},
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
// Authorization header back in one place of the answer.
func echoAnswers(t *testing.T) map[string]http.HandlerFunc {
	t.Helper()

	send := func(w io.Writer, format string, values ...any) {
		if _, err := fmt.Fprintf(w, format, values...); err != nil {
			t.Logf("send the answer: %v", err)
		}
	}

	raw := func(answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("take the connection: %v", err)

				return
			}

			send(conn, answer, r.Header.Get("Authorization"))

			if err := conn.Close(); err != nil {
				t.Logf("close the connection: %v", err)
			}
		}
	}

	answers := map[string]http.HandlerFunc{
		"status line":    raw("HTTP/1.1 400 bad %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"),
		"malformed line": raw("bad %s\r\n\r\n"),
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "http://127.0.0.1:1/"+strings.ReplaceAll(r.Header.Get("Authorization"), " ", "/"))
			w.WriteHeader(http.StatusTemporaryRedirect)
		},
	}

	for _, status := range []int{200, 201, 202, 400, 401, 403, 404, 409, 500, 503} {
		answers[fmt.Sprintf("JSON %d", status)] = func(w http.ResponseWriter, r *http.Request) {
			text := "bad header " + r.Header.Get("Authorization") + ", request " + echoRequestID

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
		answers[fmt.Sprintf("text %d", status)] = func(w http.ResponseWriter, r *http.Request) {
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")

			w.WriteHeader(status)
			send(w, "bad header %s %s, request %s",
				token, base64.StdEncoding.EncodeToString([]byte("user:"+token)), echoRequestID)
		}
	}

	return answers
}

// TestNoCommandPrintsItsTokenFromAnAnswer runs each command of the command
// table against a server that sends the token back. A new command fails the
// test until a person adds its arguments, or the reason why it sends no token.
func TestNoCommandPrintsItsTokenFromAnAnswer(t *testing.T) {
	token := "fake-" + rand.Text()
	t.Setenv("DUSTPAN_ADMIN_TOKEN", token)
	t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", "")

	encoded := strings.TrimRight(base64.StdEncoding.EncodeToString([]byte("user:"+token)), "=")

	for name, answer := range echoAnswers(t) {
		t.Run(name, func(t *testing.T) {
			var (
				calls atomic.Int64
				stop  atomic.Pointer[context.CancelFunc]
			)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// A command that polls ends here, not at a time limit.
				if r.Header.Get("Authorization") == "Bearer "+token && calls.Add(1) == maxEchoCalls {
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

				var out bytes.Buffer

				err := command.Run(ctx, args, &out, &out)

				cancel()

				if err != nil {
					out.WriteString(err.Error())
				}

				printed := out.String()
				if calls.Load() == 0 {
					t.Errorf("%s: the command sent no token: %s", path, printed)
				}

				if strings.Contains(printed, token) || strings.Contains(printed, encoded) {
					t.Errorf("%s: the command printed its token", path)
				}

				if strings.HasSuffix(name, " 400") && !strings.Contains(printed, echoRequestID) {
					t.Errorf("%s: the useful part of the error is gone: %s", path, printed)
				}
			}
		})
	}
}
