package cli_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/store/pgtransport"
)

// TestCheckDatabaseTransport sends each mode to the command rule alone, with
// and without the setting. Only verify-full passes without the setting, and
// an unknown mode fails closed also with it. Remove the check and the refused
// cases fail.
func TestCheckDatabaseTransport(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		mode             pgtransport.Mode
		refused, allowed bool
	}{
		{pgtransport.ModeVerifyFull, false, false},
		{pgtransport.ModeVerifyCA, true, false},
		{pgtransport.ModeRequire, true, false},
		{pgtransport.ModeDisable, true, false},
		{pgtransport.ModeUnixSocket, true, false},
		{"", true, true},
		{"prefer", true, true},
		{"verify-full ", true, true},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			t.Parallel()

			transport := pgtransport.Transport{Mode: tc.mode, Host: "db.example:5432"}

			for allow, want := range map[bool]bool{false: tc.refused, true: tc.allowed} {
				err := cli.CheckDatabaseTransport(cli.DatabaseSettings{URL: "", AllowInsecure: allow}, transport)
				if errors.Is(err, cli.ErrDatabaseTransport) != want {
					t.Fatalf("allow %v: err = %v, want refused %v", allow, err, want)
				}

				if want && !strings.Contains(err.Error(), "sslmode=verify-full") {
					t.Fatalf("the error does not name the fix: %v", err)
				}
			}
		})
	}
}

// TestDatabaseTransportText checks the exact text of each refusal: the
// setting, its source, the mode, the fix and the opt-in. It does not hold the
// host: a part of a password can stand in the place of the host.
func TestDatabaseTransportText(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		url   string
		allow bool
		want  string
	}{
		{
			"postgres://db.example/app?sslmode=require", false,
			"invalid --database (DUSTPAN_DATABASE), set by the flag: the database URL uses sslmode require, which does not verify the server. " +
				"Set sslmode=verify-full in the database URL, with sslrootcert=<file> for a private CA. " +
				"To accept a connection without verified TLS, set --allow-insecure-database " +
				"(DUSTPAN_ALLOW_INSECURE_DATABASE).",
		},
		{
			"postgres://db.example/app", true,
			"invalid --database (DUSTPAN_DATABASE), set by the flag: the database URL uses sslmode prefer or has no " +
				"sslmode, which can fall back to plain text. " +
				"Set sslmode=verify-full in the database URL, with sslrootcert=<file> for a private CA. " +
				"To accept a connection without verified TLS, set sslmode=disable, require or verify-ca, " +
				"and --allow-insecure-database (DUSTPAN_ALLOW_INSECURE_DATABASE).",
		},
	} {
		_, err := cli.DatabaseTransport(cli.DatabaseSettings{
			URL: tc.url, Source: cli.SourceFlag, AllowInsecure: tc.allow,
		})
		if err == nil || err.Error() != tc.want {
			t.Fatalf("%s: err =\n%v\nwant\n%s", tc.url, err, tc.want)
		}

		if !errors.Is(err, cli.ErrDatabaseTransport) {
			t.Fatalf("%s: err = %v, want ErrDatabaseTransport", tc.url, err)
		}
	}
}

// TestDatabaseTransportAnswersTheMode checks the transport that a passed URL
// answers, so serve can log the mode and the host, and that a value of
// another form passes to the form checks.
func TestDatabaseTransportAnswersTheMode(t *testing.T) {
	t.Parallel()

	got, err := cli.DatabaseTransport(
		cli.DatabaseSettings{URL: "postgres://db.example/app?sslmode=disable", AllowInsecure: true},
	)
	if err != nil || got.Mode != pgtransport.ModeDisable || got.Host != "db.example:5432" {
		t.Fatalf("disable: got %+v, err %v", got, err)
	}

	got, err = cli.DatabaseTransport(
		cli.DatabaseSettings{URL: "sqlite:/var/lib/opendustpan/dustpan.db", AllowInsecure: false},
	)
	if err != nil || got.Mode != "" {
		t.Fatalf("sqlite: got %+v, err %v", got, err)
	}
}

// TestAllowInsecureDatabaseIsDeclared checks that the settings resource
// declares the setting with its file key, static only, and as a setting that
// can reduce security.
func TestAllowInsecureDatabaseIsDeclared(t *testing.T) {
	t.Parallel()

	for _, d := range cli.SettingDeclarations() {
		if d.Key != "database.allowInsecureTransport" {
			continue
		}

		if d.Database || d.ReducesSecurity == nil || d.Default != "false" {
			t.Fatalf("declaration = %+v", d)
		}

		if !d.ReducesSecurity("false", "true") || d.ReducesSecurity("true", "false") {
			t.Fatal("the change to true must reduce security, and the change to false must not")
		}

		return
	}

	t.Fatal("database.allowInsecureTransport is not declared")
}

// TestDatabaseTransportRefusesAHostileURL sends hostile URLs to the command
// rule: a later sslmode that weakens an earlier verify-full, and a root CA
// file that is missing. Each one is refused without the setting, and the
// missing file is refused also with it.
func TestDatabaseTransportRefusesAHostileURL(t *testing.T) {
	t.Parallel()

	missing := filepath.Join(t.TempDir(), "missing.pem")

	for _, tc := range []struct {
		url     string
		allowed bool
	}{
		{"postgres://db.example/app?sslmode=verify-full&sslmode=disable", true},
		{"postgres://db.example/app?sslmode=verify-full&sslmode=require", true},
		{"postgres://db.example/app?sslmode=verify-full&sslmode=prefer", false},
		{"postgres://db.example/app?sslmode=verify-full&sslrootcert=" + missing, false},
	} {
		for _, allow := range []bool{false, true} {
			got, err := cli.DatabaseTransport(cli.DatabaseSettings{URL: tc.url, AllowInsecure: allow})
			if (err == nil) != (allow && tc.allowed) {
				t.Fatalf("%s, allow %v: got %+v, err %v", tc.url, allow, got, err)
			}

			if err == nil && got.Verified() {
				t.Fatalf("%s: got %+v, want a mode below verify-full", tc.url, got)
			}
		}
	}
}
