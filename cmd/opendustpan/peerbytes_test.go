package main

import (
	"crypto/rand"
	"encoding/base64"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/defaultlog"
	"opendustpan.org/opendustpan/internal/defaultlog/defaultlogtest"
)

// TestACommandWritesNoBytesOfThePeer runs a command of the built binary against a
// server that sends the admin token back after its answer.
func TestACommandWritesNoBytesOfThePeer(t *testing.T) {
	t.Parallel()

	const id = "bkp-aaaaaaaaaaaaaaaaaaaa"

	token := "fake-" + rand.Text()
	url := defaultlogtest.EchoServer(t, func(method, _ string) (int, string) {
		if method == http.MethodPost {
			return http.StatusAccepted, `{"id":"` + id + `"}`
		}

		return http.StatusOK, `{"id":"` + id + `","state":"failed","error":"no target"}`
	})

	dir := buildBinary(t)

	if !defaultlogtest.Repeat(func() bool {
		stderr := runBinary(t, exec.CommandContext(t.Context(), "./opendustpan", "backup"), dir,
			"DUSTPAN_ADMIN_TOKEN="+token, "DUSTPAN_SERVER="+url)
		if strings.Contains(stderr, token) {
			t.Fatalf("standard error holds the token: %s", stderr)
		}

		return strings.Contains(stderr, defaultlog.Message)
	}) {
		t.Error("standard error holds no record of the line")
	}
}

// TestTheServerSendsALibraryLineToItsSinks starts the built server with a file as
// its only log sink and with an S3 store that sends the session token back after its
// answer. The record of the library line is in the file, and not on standard error.
//
// Guard under test: the redirect of the default logger in the run of serve.
func TestTheServerSendsALibraryLineToItsSinks(t *testing.T) {
	t.Parallel()

	dir, token := t.TempDir(), "fake-"+rand.Text()
	sink, key := filepath.Join(dir, "server.log"), filepath.Join(dir, "key")

	seed := make([]byte, 32)
	_, _ = rand.Read(seed)

	if err := os.WriteFile(key, []byte(base64.StdEncoding.EncodeToString(seed)), 0o600); err != nil {
		t.Fatal(err)
	}

	// The store accepts a second conditional write, so the server refuses it and
	// ends at its start.
	url := defaultlogtest.EchoServer(t, func(string, string) (int, string) { return http.StatusOK, "" })

	binDir := buildBinary(t)
	variables := []string{
		"DUSTPAN_ADMIN_TOKEN=fake-" + rand.Text() + rand.Text(), "AWS_ACCESS_KEY_ID=fake-id",
		"AWS_SECRET_ACCESS_KEY=fake-key", "AWS_SESSION_TOKEN=" + token,
		"DUSTPAN_DATABASE=sqlite:" + filepath.Join(dir, "server.db"), "DUSTPAN_LISTEN=127.0.0.1:0",
		"DUSTPAN_KEY_ENCRYPTION_KEY_FILE=" + key, "DUSTPAN_LOG_SINK=file:" + sink,
		"DUSTPAN_BLOB_STORE=s3://bucket", "DUSTPAN_S3_ENDPOINT=" + url,
	}

	if !defaultlogtest.Repeat(func() bool {
		stderr := runBinary(t, exec.CommandContext(t.Context(), "./opendustpan", "serve"), binDir, variables...)

		records, err := fs.ReadFile(os.DirFS(dir), "server.log")
		if err != nil {
			t.Fatalf("read the log sink: %v\n%s", err, stderr)
		}

		if strings.Contains(stderr, defaultlog.Message) || strings.Contains(stderr+string(records), token) {
			t.Fatalf("the output holds the token, or standard error holds the record: %s\n%s", stderr, records)
		}

		return strings.Contains(string(records), defaultlog.Message)
	}) {
		t.Error("the sink holds no record of the line")
	}
}
