package main

import (
	"bytes"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/accesstoken"
)

const holdPath = "/api/dustpan/v1/namespaces/acme/units/ws-1/change-hold"

const dispatchPreview = `{"namespace":"acme","unit":"ws-1","changeHolds":[` +
	`{"job":"job-a","reason":"restored","openedAt":"2026-01-02T03:04:05Z"}]}`

type holdDispatch struct {
	name, input       string
	read, write, exit int
	posts             int32
}

func TestReleaseHoldDispatch(t *testing.T) {
	t.Setenv("DUSTPAN_SERVER", "https://invalid.invalid")
	t.Setenv("DUSTPAN_ALLOW_TLS12", "false")
	t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", "")
	for _, tc := range []holdDispatch{
		{"decline", "no\n", 200, 204, 1, 0},
		{"eof", "", 200, 204, 1, 0},
		{"confirm", "yes\n", 200, 204, 0, 1},
		{"preview redirect", "yes\n", 307, 204, 1, 0},
		{"release redirect", "yes\n", 200, 307, 1, 1},
		{"changed", "yes\n", 200, 409, 1, 1},
		{"explicit", "no\n", 200, 204, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", accesstoken.SecretPrefix+strings.Repeat("x", 43))
			tc.check(t)
		})
	}
}

func (tc holdDispatch) check(t *testing.T) {
	t.Helper()
	token := os.Getenv("DUSTPAN_ADMIN_TOKEN")
	_, input := pipeWith(t, tc.input)
	old := os.Stdin
	os.Stdin = input
	t.Cleanup(func() { os.Stdin = old })
	var gets, posts atomic.Int32
	srv := httptest.NewTLSServer(tc.handler(t, token, &gets, &posts))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "ca.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(path, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"units",
		"release-hold",
		"--namespace",
		"acme",
		"ws-1",
		"--reason",
		"operator notes",
		"--server",
		srv.URL,
		"--ca-file",
		path,
		"--allow-tls12",
	}
	if tc.name == "explicit" {
		args = append(args, "--yes")
	}
	var out bytes.Buffer
	code := execute(t.Context(), args, &out, &out, run)
	if code != tc.exit || gets.Load() != 1 || posts.Load() != tc.posts {
		t.Fatalf("exit %d, GETs %d, POSTs %d", code, gets.Load(), posts.Load())
	}
	if strings.Contains(out.String(), token) || strings.Contains(out.String(), "operator notes") {
		t.Fatal("exposed credential or reason")
	}
	if tc.read == 200 && !strings.Contains(out.String(), "job-a") {
		t.Fatal("missing preview")
	}
}

func (tc holdDispatch) handler(t *testing.T, token string, gets, posts *atomic.Int32) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("wrong credential")
		}
		w.Header().Set("Location", "/redirect")
		switch {
		case r.Method == http.MethodGet && r.URL.RequestURI() == holdPath:
			gets.Add(1)
			w.WriteHeader(tc.read)
			if _, err := io.WriteString(w, dispatchPreview); err != nil {
				t.Error(err)
			}
		case r.Method == http.MethodPost && r.URL.RequestURI() == holdPath+"/release":
			posts.Add(1)
			tc.reply(t, token, w, r)
		default:
			t.Error("unexpected request or followed redirect")
			w.WriteHeader(http.StatusBadRequest)
		}
	})
}

func (tc holdDispatch) reply(t *testing.T, token string, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil || string(body) != `{"jobs":["job-a"],"reason":"operator notes"}` {
		t.Error("wrong release request")
	}
	w.WriteHeader(tc.write)
	if tc.write == http.StatusNoContent {
		return
	}
	if _, err = io.WriteString(w, token+" operator notes"); err != nil {
		t.Error(err)
	}
}
