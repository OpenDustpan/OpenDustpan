package main

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/cli/client"
)

// TestServeRefusesAnInsecureDatabase proves that serve stops with the one
// message before it opens the store: a mode below verify-full without the
// setting, and a fallback mode also with the setting.
func TestServeRefusesAnInsecureDatabase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"require", []string{"--database", "postgres://127.0.0.1:1/app?sslmode=require"}, "which does not verify the server"},
		{"socket", []string{"--database", "postgres:///app?host=/var/run/postgresql"}, "sslmode unix-socket"},
		{
			"prefer with the setting",
			[]string{"--database", "postgres://127.0.0.1:1/app?sslmode=prefer", "--allow-insecure-database"},
			"which can fall back to plain text",
		},
		{
			"no sslmode with the setting",
			[]string{"--database", "postgres://127.0.0.1:1/app", "--allow-insecure-database"},
			"which can fall back to plain text",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			args := append(slices.Clone(tc.args),
				"--key-encryption-key-file", filepath.Join(t.TempDir(), "missing.key"), "--listen", "127.0.0.1:0")

			err := serveWith(t.Context(), args, io.Discard, false, time.Millisecond)
			if !errors.Is(err, cli.ErrDatabaseTransport) {
				t.Fatalf("serve = %v, want ErrDatabaseTransport", err)
			}

			for _, want := range []string{tc.want, "sslmode=verify-full", "--allow-insecure-database"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("serve error %q does not hold %q", err, want)
				}
			}
		})
	}
}

// TestServeWarnsWithTheInsecureSetting proves the WARN line of a start with
// the setting and a weaker mode, and that no line comes without the setting
// or with verify-full.
func TestServeWarnsWithTheInsecureSetting(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		url   string
		allow bool
		warn  bool
	}{
		{"postgres://db.example/app?sslmode=disable", true, true},
		{"postgres://db.example/app?sslmode=require", true, true},
		{"postgres://db.example/app?sslmode=verify-full", true, false},
		{"postgres://db.example/app?sslmode=disable", false, false},
		{"sqlite:/var/lib/opendustpan/dustpan.db", true, false},
	} {
		var logs bytes.Buffer

		logger := slog.New(slog.NewTextHandler(&logs, nil))
		warnInsecureDatabase(t.Context(), logger, cli.DatabaseSettings{URL: tc.url, AllowInsecure: tc.allow})

		got := logs.String()
		if !tc.warn {
			if got != "" {
				t.Fatalf("%s, allow %v: logged %q", tc.url, tc.allow, got)
			}

			continue
		}

		for _, want := range []string{
			"level=WARN", `msg="` + cli.DatabaseTransportWarning + `"`, "host=db.example:5432",
			"setting=allow-insecure-database",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("%s: log %q does not hold %q", tc.url, got, want)
			}
		}

		if strings.Count(got, "\n") != 1 {
			t.Fatalf("%s: want one line, got %q", tc.url, got)
		}
	}
}

// TestDoctorAgreesWithServeOnTheDatabase proves that doctor fails exactly
// when serve refuses the database URL, with the same text, and warns when
// the setting lets a weaker mode start.
func TestDoctorAgreesWithServeOnTheDatabase(t *testing.T) {
	t.Parallel()

	for _, url := range []string{
		"postgres://db.example/app?sslmode=verify-full",
		"postgres://db.example/app?sslmode=verify-ca",
		"postgres://db.example/app?sslmode=require",
		"postgres://db.example/app?sslmode=disable",
		"postgres:///app?host=/var/run/postgresql",
		"postgres://db.example/app?sslmode=prefer",
		"postgres://db.example/app",
	} {
		checkDoctorAgrees(t, cli.DatabaseSettings{URL: url, Source: cli.SourceFlag, AllowInsecure: false})
		checkDoctorAgrees(t, cli.DatabaseSettings{URL: url, Source: cli.SourceFlag, AllowInsecure: true})
	}
}

// checkDoctorAgrees runs the check of serve and doctor on url and compares
// the two answers.
func checkDoctorAgrees(t *testing.T, s cli.DatabaseSettings) {
	t.Helper()

	url, allow := s.URL, s.AllowInsecure

	serveErr := checkDatabaseFlag(url, allow)

	args := []string{"--database", url}
	if allow {
		args = append(args, "--allow-insecure-database")
	}

	line := doctorLine(t, args, "database:")

	switch {
	case serveErr != nil:
		// checkDatabaseFlag does not know the source: serve adds it later.
		text := strings.Replace(line, ", set by the flag", "", 1)
		if !strings.HasPrefix(line, "fail") || !strings.Contains(text, serveErr.Error()) {
			t.Fatalf("%s, allow %v: serve = %v, doctor line = %q", url, allow, serveErr, line)
		}
	case allow && !strings.Contains(url, "verify-full"):
		if !strings.HasPrefix(line, "warn") || !strings.Contains(line, cli.DatabaseTransportWarning) {
			t.Fatalf("%s, allow %v: doctor line = %q, want a warning", url, allow, line)
		}
	default:
		if !strings.HasPrefix(line, "pass") {
			t.Fatalf("%s, allow %v: doctor line = %q, want pass", url, allow, line)
		}
	}
}

// doctorLine runs doctor with args and answers its first line that holds
// name. The exit code does not matter here: other checks may fail.
func doctorLine(t *testing.T, args []string, name string) string {
	t.Helper()

	var stdout, stderr bytes.Buffer

	err := client.Doctor(t.Context(), args, &stdout, &stderr, "v1.0.0")
	if err != nil && !errors.Is(err, client.ErrDoctorFailed) {
		t.Fatalf("doctor: %v", err)
	}

	for line := range strings.SplitSeq(stdout.String(), "\n") {
		if strings.Contains(line, name) {
			return strings.TrimSpace(line)
		}
	}

	t.Fatalf("doctor printed no %s line:\n%s", name, stdout.String())

	return ""
}
