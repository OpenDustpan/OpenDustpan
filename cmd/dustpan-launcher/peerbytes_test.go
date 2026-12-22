package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/defaultlog"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// shortAnswer is an answer whose Content-Length names the body {} only, with
// more bytes after it.
func shortAnswer(status int, more []byte) string {
	return fmt.Sprintf("HTTP/1.1 %d Test\r\nContent-Length: 2\r\n\r\n{}%s", status, more)
}

// jsonAnswer is a correct answer with the JSON of v.
func jsonAnswer[T any](t *testing.T, v *T) string {
	t.Helper()

	raw, err := json.Marshal(v)
	if err != nil {
		t.Errorf("encode the answer: %v", err)
	}

	return fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(raw), raw)
}

// farExpiry is an end of a claim that no run of the test reaches.
func farExpiry() time.Time { return time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC) }

// sessionAnswer opens a session for job with one tool step.
func sessionAnswer(t *testing.T, job string) string {
	t.Helper()

	return jsonAnswer(t, &protocol.SessionResponse{
		Session: "ses-1", ExpiresAt: farExpiry(), Lease: protocol.FromStd(time.Minute),
		AssignmentVersion: runner.AssignmentVersion,
		Assignment: protocol.Assignment{
			Namespace: "acme", Unit: "opentofu/acme/net", Tool: "opentofu", Job: job, Phase: "plan", Sweep: "",
			ServerURL: "https://dustpan.example.com", Source: nil, Plan: nil, GitCredentials: "none", GitHelper: "",
			Profile: "", Steps: []protocol.Step{{
				Name: "tool", Role: "tool", Args: []string{"true"}, Env: nil, Dir: "", Timeout: 0, AllowFailure: false,
				ChangesResources: false, Outputs: nil,
			}},
		},
	})
}

// rawAddress is the URL of a raw server and the file with its certificate.
type rawAddress struct{ url, ca string }

// rawServer serves TLS on a local address and writes the bytes of answer to each
// request, with no check of them.
func rawServer(t *testing.T, answer func(path string, body []byte) string) rawAddress {
	t.Helper()

	// The certificate of httptest is for 127.0.0.1.
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(certs.Close)

	file := filepath.Join(t.TempDir(), "ca.pem")
	block := &pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: certs.Certificate().Raw}

	if err := os.WriteFile(file, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatalf("write the certificate: %v", err)
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	ln = tls.NewListener(ln, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: certs.TLS.Certificates})
	served := make(chan struct{})

	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil {
			t.Errorf("close the listener: %v", closeErr)
		}

		<-served
	})

	go func() {
		defer close(served)

		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}

			go serveRaw(conn, answer)
		}
	}()

	return rawAddress{url: "https://" + ln.Addr().String(), ca: file}
}

// serveRaw answers each request of conn until the launcher closes it.
func serveRaw(conn net.Conn, answer func(path string, body []byte) string) {
	defer func() {
		if err := conn.Close(); err != nil {
			// The launcher closed the connection first.
			return
		}
	}()

	in := bufio.NewReader(conn)

	for {
		req, err := http.ReadRequest(in)
		if err != nil {
			return
		}

		body, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}

		if _, err = io.WriteString(conn, answer(req.URL.Path, body)); err != nil {
			return
		}
	}
}

// runBinary starts the built launcher with token on its handoff pipe against the
// server, and returns its standard error.
func runBinary(t *testing.T, bin, token string, answer func(path string, body []byte) string) string {
	t.Helper()

	srv := rawServer(t, answer)

	var stderr bytes.Buffer

	cmd := command(bin, "run", "--server", srv.url, "--handoff", "pipe", "--secrets-dir", "/dev/shm",
		"--work-dir", t.TempDir())
	cmd.Env = []string{"PATH=/usr/bin:/bin", "SSL_CERT_FILE=" + srv.ca}
	cmd.ExtraFiles = []*os.File{handoffPipe(t, token)}
	cmd.Stderr = &stderr

	var exit *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
		t.Fatalf("run the launcher: %v", err)
	}

	return stderr.String()
}

// TestTheBinaryWritesNoBytesOfThePeer starts the built launcher against servers
// that put a token where only net/http or the audit record of the launcher can
// write it.
func TestTheBinaryWritesNoBytesOfThePeer(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the mode run needs Linux")
	}

	if !onMemory("/dev/shm") {
		t.Skip("needs /dev/shm on tmpfs")
	}

	bin := buildLauncher(t)
	// The launcher never gets the job token in an answer that it can read, so no
	// mask knows it.
	handoff, unknown := "dph_"+rand.Text(), "djt_"+rand.Text()

	for name, tc := range map[string]struct {
		answer func(path string, body []byte) string
		want   string
	}{
		"refusal with a short Content-Length": {
			// The launcher ends after this answer, so net/http does not always
			// have the time to write its line.
			func(_ string, body []byte) string { return shortAnswer(http.StatusBadRequest, body) },
			"the server answered 400",
		},
		"session with more bytes after it": {
			func(path string, body []byte) string {
				if path == protocol.PathSession {
					return sessionAnswer(t, "job-1") + string(body)
				}

				return "HTTP/1.1 204 No Content\r\n\r\n"
			},
			defaultlog.Message,
		},
		"credentials with a short Content-Length": {
			func(path string, _ []byte) string {
				switch path {
				case protocol.PathSession:
					return sessionAnswer(t, "job-1")
				case protocol.PathSessionCredentials:
					return shortAnswer(http.StatusOK, []byte(`{"token":"`+unknown+`"}`))
				case protocol.PathSessionRenew:
					return jsonAnswer(t, &protocol.RenewResponse{
						ExpiresAt: farExpiry(), Canceled: false, SessionOpen: false,
					})
				default:
					return "HTTP/1.1 204 No Content\r\n\r\n"
				}
			},
			defaultlog.Message,
		},
		"claim that is the token": {
			func(string, []byte) string { return sessionAnswer(t, handoff) },
			`msg="refuse the step"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			stderr := runBinary(t, bin, handoff, tc.answer)
			if strings.Contains(stderr, handoff) || strings.Contains(stderr, unknown) {
				t.Errorf("standard error holds a token: %s", stderr)
			}

			if !strings.Contains(stderr, tc.want) {
				t.Errorf("standard error does not hold %q: %s", tc.want, stderr)
			}
		})
	}
}

// errNoServer is the answer of noServer.
var errNoServer = errors.New("no server")

// noServer is a transport that gets no answer.
type noServer struct{}

func (noServer) Do(context.Context, *session.Request) (*session.Response, error) {
	return nil, errNoServer
}

// maskedLogger returns the logger of the binary on out. A run with no server
// gave token to its mask before.
func maskedLogger(t *testing.T, out io.Writer, token string) *slog.Logger {
	t.Helper()

	mask := run.NewLogMask()
	log := newLogger(out, mask)
	workDir, memDir := t.TempDir(), t.TempDir()

	store, err := newStepState(workDir)
	if err != nil {
		t.Fatalf("newStepState = %v", err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("close the store: %v", closeErr)
		}
	})

	cfg := &run.Config{
		Client: &session.Client{
			Server: "https://dustpan.example.com", Transport: noServer{}, Release: "0.0.1", Now: nil, StepUser: nil,
		},
		Handoff: "", WorkDir: workDir, Path: "", Logger: log, LogMask: mask, Stop: nil, Grace: nil, RenewEvery: 0,
		ChunkSize: 0, FlushEvery: 0, Retry: time.Millisecond, Sleep: nil, StepState: store, Audit: logAudit{log: log},
		StepUser: nil, SecretsDir: memDir, Capabilities: run.ReadCapabilities,
	}
	cfg.Handoff = token

	run.Run(t.Context(), cfg)

	return log
}

// TestTheLogOfTheAuditIsMasked checks the mask below the logger alone: it calls
// the audit of the binary with a token in each value, past the checks of the
// package run.
func TestTheLogOfTheAuditIsMasked(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer

	token := "dph_" + rand.Text()
	log := maskedLogger(t, &stderr, token)
	audit := logAudit{log: log}

	for name, record := range map[string]func() error{
		"refusal": func() error { return audit.RecordStepRefusal(t.Context(), token+"/plan", token, "bad "+token) },
		"kill": func() error {
			return audit.RecordSweepKill(t.Context(), token, token, run.SweepKill{PID: 1, Comm: token})
		},
		"failure": func() error { return audit.RecordSweepFailure(t.Context(), token, token, token) },
		"any value": func() error {
			log.WithGroup(token).Info("x", slog.Any(token, &struct{ B []byte }{[]byte(token)}), slog.Any("b", []byte(token)))

			return nil
		},
	} {
		stderr.Reset()

		if err := record(); err != nil {
			t.Errorf("%s: %v", name, err)
		}

		if got := stderr.String(); strings.Contains(got, token) || !strings.Contains(got, launcher.MaskText) {
			t.Errorf("%s: the log holds the token or no mask: %s", name, got)
		}
	}
}
