package cli_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/accesstoken"
)

const (
	holdViewPath = "/api/dustpan/v1/namespaces/acme/units/ws-1/change-hold"
	holdView     = `{"namespace":"acme","unit":"ws-1","changeHolds":[` +
		`{"job":"job-a","reason":"lease-ended","openedAt":"2026-01-02T03:04:05Z"},` +
		`{"job":"job-b","reason":"restored","openedAt":"2026-01-02T03:04:06Z"},` +
		`{"job":"job-a","reason":"restored","openedAt":"2026-01-02T03:04:07Z"}]}`
	holdExplanation = "private operator notes"
)

func holdSecret() string { return accesstoken.SecretPrefix + strings.Repeat("x", 43) }

type holdResponder struct {
	t           *testing.T
	gets, posts atomic.Int32
	read, write int
	body        string
	query       string
}

func newHoldResponder(t *testing.T, read, write int, body string) *holdResponder {
	t.Helper()
	var s holdResponder
	s.t, s.read, s.write, s.body = t, read, write, body
	return &s
}

func (s *holdResponder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+holdSecret() {
		s.t.Error("wrong credential")
	}
	switch {
	case r.Method == http.MethodGet && r.URL.RequestURI() == holdViewPath+s.query:
		s.gets.Add(1)
		w.Header().Set("Location", "/redirect")
		w.WriteHeader(s.read)
		if _, err := io.WriteString(w, s.body); err != nil {
			return
		}
	case r.Method == http.MethodPost && r.URL.RequestURI() == holdViewPath+"/release"+s.query:
		s.posts.Add(1)
		data, err := io.ReadAll(r.Body)
		if err != nil || string(data) != `{"jobs":["job-a","job-b"],"reason":"private operator notes"}` {
			s.t.Error("wrong confirmed job set or reason")
		}
		w.Header().Set("Location", "/redirect")
		w.WriteHeader(s.write)
		if s.write != http.StatusNoContent {
			if _, err = io.WriteString(w, holdSecret()+holdExplanation); err != nil {
				s.t.Error(err)
			}
		}
	default:
		s.t.Error("unexpected request or followed redirect")
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (s *holdResponder) run(input string, args ...string) (string, error) {
	t := s.t
	t.Helper()
	srv := httptest.NewServer(s)
	defer srv.Close()
	args = append(args, "--server", srv.URL)
	var out, diagnostic strings.Builder
	err := cli.ReleaseHold(strings.NewReader(input))(t.Context(), args, &out, &diagnostic)
	text := out.String() + diagnostic.String() + fmt.Sprint(err)
	if strings.Contains(text, holdSecret()) || strings.Contains(text, holdExplanation) {
		t.Fatal("output or error disclosed the credential or reason")
	}
	return out.String(), err
}

func TestReleaseHoldConfirmation(t *testing.T) {
	t.Setenv("DUSTPAN_ALLOW_TLS12", "false")
	for _, tc := range []struct {
		name, input string
		flags       []string
		status      int
		posts       int32
	}{
		{"confirmed", "yes\n", nil, 204, 1},
		{"declined", "no\n", nil, 204, 0},
		{"eof", "", nil, 204, 0},
		{"explicit", "", []string{"--yes"}, 204, 1},
		{"changed", "yes\n", nil, 409, 1},
		{"post redirect", "yes\n", nil, 307, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", holdSecret())
			s := newHoldResponder(t, 200, tc.status, holdView)
			args := append([]string{"--namespace", "acme", "ws-1", "--reason", holdExplanation}, tc.flags...)
			out, err := s.run(tc.input, args...)
			if s.gets.Load() != 1 || s.posts.Load() != tc.posts || (err == nil) != (tc.status == 204 && tc.posts == 1) {
				t.Fatalf("GETs %d, POSTs %d, error %v", s.gets.Load(), s.posts.Load(), err)
			}
			if strings.Count(out, "job-a") != 2 || !strings.Contains(out, "job-b") ||
				strings.Contains(out, "Type yes") != (tc.flags == nil) {
				t.Fatal("incomplete preview or wrong prompt")
			}
		})
	}
}

func TestReleaseHoldRejectsPreview(t *testing.T) {
	t.Setenv("DUSTPAN_ALLOW_TLS12", "false")
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"forbidden", 403, holdSecret() + holdExplanation},
		{"redirect", 307, holdView},
		{"too large", 200, holdView + strings.Repeat(" ", 1<<20)},
		{"extra document", 200, holdView + "{}"},
		{"unknown field", 200, strings.Replace(holdView, "{", `{"extra":false,`, 1)},
		{"duplicate", 200, strings.Replace(holdView, "{", `{"namespace":"other",`, 1)},
		{"nested duplicate", 200, strings.Replace(holdView, `"job"`, `"job":"job-hidden","job"`, 1)},
		{"case", 200, strings.Replace(holdView, "job", "Job", 1)},
		{"wrong unit", 200, strings.Replace(holdView, "ws-1", "ws-2", 1)},
		{"wrong namespace", 200, strings.Replace(holdView, "acme", "other", 1)},
		{"hidden job", 200, strings.Replace(holdView, "job-a", `job-a\n`, 1)},
		{"no jobs", 200, `{"namespace":"acme","unit":"ws-1","changeHolds":[]}`},
		{"bad time", 200, strings.Replace(holdView, "2026", holdExplanation, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", holdSecret())
			s := newHoldResponder(t, tc.status, 204, tc.body)
			out, err := s.run("yes\n", "--yes", "ws-1", "--namespace=acme", "--reason="+holdExplanation)
			if err == nil || out != "" || s.gets.Load() != 1 || s.posts.Load() != 0 {
				t.Fatal("unsafe or incomplete preview reached confirmation")
			}
		})
	}
}

func TestReleaseHoldRejectsArguments(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", holdSecret())
	for _, args := range [][]string{
		{"--namespace", "acme", "ws-1", "--reason", " "},
		{"--namespace", "acme", "ws-1", "--reason", "--yes"},
		{"--namespace", "acme", "ws-1", "--reason", holdExplanation, "--yes=" + holdExplanation},
		{"--namespace", "acme", "ws-1", "--reason", holdExplanation, "--namespace", "other"},
		{"--namespace", "acme", "ws-1", "ws-2", "--reason", holdExplanation},
		{"--namespace", "acme", "../ws-1", "--reason", holdExplanation},
		{"--namespace", "bad/name", "ws-1", "--reason", holdExplanation},
		{"--namespace", "acme", "ws-1", "--reason", holdExplanation, "--token", holdSecret()},
	} {
		s := newHoldResponder(t, 200, 204, holdView)
		if _, err := s.run("yes\n", args...); err == nil || s.gets.Load() != 0 {
			t.Fatal("invalid command reached server")
		}
	}
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "bootstrap")
	s := newHoldResponder(t, 200, 204, holdView)
	_, err := s.run("yes\n", "ws-1", "--namespace", "acme", "--reason", holdExplanation)
	if err == nil || s.gets.Load() != 0 {
		t.Fatal("bootstrap token reached server")
	}
}

func TestReleaseHoldTokenFile(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")
	t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", writeTokenFile(t, holdSecret()+"\n", 0o600))
	s := newHoldResponder(t, 200, 204, holdView)
	out, err := s.run("", "--allow-tls12=false", "--yes", "--namespace=acme", "--reason="+holdExplanation, "ws-1")
	if err != nil || s.gets.Load() != 1 || s.posts.Load() != 1 || !strings.Contains(out, "job-b") {
		t.Fatal("failed to release with a token file and flags before the unit ID")
	}
}

func TestReleaseHoldDeletedAt(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", holdSecret())
	const stamp = "2026-12-01T10:00:00.123Z"
	for _, tc := range []struct {
		name        string
		read, write int
		posts       int32
	}{
		{"selected", 200, 204, 1},
		{"preview missing", 404, 204, 0},
		{"deleted again", 200, 404, 1},
		{"changed", 200, 409, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ALLOW_TLS12", "false")
			s := newHoldResponder(t, tc.read, tc.write, previewWithDeletion(`"`+stamp+`"`))
			s.query = "?deletedAt=2026-12-01T10%3A00%3A00.123Z"
			out, err := s.run(
				"yes\n",
				"--namespace",
				"acme",
				"ws-1",
				"--deleted-at",
				stamp,
				"--reason",
				holdExplanation,
			)
			if (err == nil) != (tc.read == 200 && tc.write == 204) || s.gets.Load() != 1 || s.posts.Load() != tc.posts {
				t.Fatalf("GETs %d, POSTs %d, error %v", s.gets.Load(), s.posts.Load(), err)
			}
			if tc.posts > 0 && !strings.Contains(out, stamp) {
				t.Fatal("deletion time absent from confirmation")
			}
		})
	}
	s := newHoldResponder(t, 200, 204, previewWithDeletion(`"2026-12-01T10:00:00Z"`))
	s.query = "?deletedAt=2026-12-01T10%3A00%3A00Z"
	_, err := s.run(
		"",
		"--deleted-at=2026-12-01T10:00:00Z",
		"--namespace",
		"acme",
		"ws-1",
		"--reason",
		holdExplanation,
		"--yes",
	)
	if err != nil || s.gets.Load() != 1 || s.posts.Load() != 1 {
		t.Fatalf("whole seconds with --yes: %v", err)
	}
}

func TestReleaseHoldRejectsDeletionSelectorBeforePreview(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", holdSecret())
	const stamp = "2026-12-01T10:00:00.123Z"
	for _, flags := range [][]string{
		{"--deleted-at"},
		{"--deleted-at="},
		{"--deleted-at", ""},
		{"--deleted-at", holdExplanation},
		{"--deleted-at", "0001-01-01T00:00:00Z"},
		{"--deleted-at", "2026-12-01T10:00:00.1234Z"},
		{"--deleted-at", "2026-12-01T10:00:00.1230Z"},
		{"--deleted-at", "2026-12-01T10:00:00+00:00"},
		{"--deleted-at", stamp + "&other=1"},
		{"--deleted-at", stamp, "--deleted-at=" + stamp},
		{"--deleted-at=" + stamp, "-deleted-at", "2026-12-01T10:00:00Z"},
	} {
		s := newHoldResponder(t, 200, 204, holdView)
		args := append([]string{"--namespace", "acme", "ws-1", "--reason", holdExplanation, "--yes"}, flags...)
		if _, err := s.run("", args...); err == nil || s.gets.Load() != 0 || s.posts.Load() != 0 {
			t.Fatal("invalid deleted-at reached server")
		}
	}
}

func previewWithDeletion(value string) string {
	return `{"deletedAt":` + value + `,` + strings.TrimPrefix(holdView, "{")
}

func TestReleaseHoldRejectsUnexpectedDeletionEcho(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", holdSecret())
	const stamp = "2026-12-01T10:00:00.123Z"
	for _, tc := range []struct {
		name string
		body string
		live bool
	}{
		{"ignored selector", holdView, false},
		{"different deletion", previewWithDeletion(`"2026-12-01T10:00:00.124Z"`), false},
		{"different precision", previewWithDeletion(`"2026-12-01T10:00:00.1230Z"`), false},
		{"null", previewWithDeletion("null"), false},
		{"wrong type", previewWithDeletion("123"), false},
		{"duplicate", previewWithDeletion(`"` + stamp + `","deletedAt":"` + stamp + `"`), false},
		{"unexpected live timestamp", previewWithDeletion(`"` + stamp + `"`), true},
		{"unexpected live null", previewWithDeletion("null"), true},
		{"unexpected live empty", previewWithDeletion(`""`), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ALLOW_TLS12", "false")
			s := newHoldResponder(t, 200, 204, tc.body)
			args := []string{"--namespace", "acme", "ws-1", "--reason", holdExplanation, "--yes"}
			if !tc.live {
				s.query = "?deletedAt=2026-12-01T10%3A00%3A00.123Z"
				args = append(args, "--deleted-at", stamp)
			}
			out, err := s.run("", args...)
			if err == nil || out != "" || s.gets.Load() != 1 || s.posts.Load() != 0 {
				t.Fatalf(
					"unbound preview: output %q, GETs %d, POSTs %d, error %v",
					out,
					s.gets.Load(),
					s.posts.Load(),
					err,
				)
			}
		})
	}
}

func TestReleaseHoldHiddenAndMissingGiveTheSameNextStep(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", holdSecret())
	const stamp = "2026-12-01T10:00:00Z"
	var first string
	for _, tc := range []struct {
		read, write int
		posts       int32
	}{
		{403, 204, 0}, {404, 204, 0}, {200, 403, 1}, {200, 404, 1},
	} {
		body := previewWithDeletion(`"` + stamp + `"`)
		if tc.read != 200 {
			body = "job-hidden " + holdSecret() + holdExplanation
		}
		s := newHoldResponder(t, tc.read, tc.write, body)
		s.query = "?deletedAt=2026-12-01T10%3A00%3A00Z"
		out, err := s.run("yes\n", "--namespace", "acme", "ws-1", "--reason", holdExplanation, "--deleted-at", stamp)
		if err == nil || s.gets.Load() != 1 || s.posts.Load() != tc.posts || (tc.posts == 0 && out != "") {
			t.Fatal("unexpected output, retry or fallback after refusal")
		}
		if first == "" {
			first = err.Error()
		}
		if err.Error() != first {
			t.Fatal("refusal distinguished a missing target")
		}
	}
	checkHoldHelp(t, first, stamp)
}

func checkHoldHelp(t *testing.T, message, stamp string) {
	t.Helper()
	if strings.Contains(message, "job-") || strings.Contains(message, "ws-1") || strings.Contains(message, stamp) {
		t.Fatal("refusal exposed target details")
	}
	const next = "opendustpan units release-hold --help"
	if !strings.Contains(message, next) || !strings.Contains(message, "--deleted-at") {
		t.Fatalf("no actionable help: %s", message)
	}
	var help strings.Builder
	if err := cli.ReleaseHold(nil)(t.Context(), []string{"--help"}, io.Discard, &help); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"namespace:read", "unit:read", "job:read", "unit:write-forced", "deletedAt", "--deleted-at"} {
		if !strings.Contains(help.String(), part) {
			t.Fatalf("missing help for %s", part)
		}
	}
}
