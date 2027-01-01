package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"flag"
	"io"
	"maps"
	"math/big"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
)

// checkedStart runs the checks of a start of serve with args, up to the log of
// the settings, and answers the settings.
func checkedStart(t *testing.T, args []string) []cli.Resolved {
	t.Helper()

	var f serveFlags

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	if err := f.register(fs); err != nil {
		t.Fatalf("register: %v", err)
	}

	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse: %v", err)
	}

	f.args = args
	f.lookup = os.LookupEnv

	if err := f.resolveLayers(fs, os.LookupEnv); err != nil {
		t.Fatalf("resolve: %v", err)
	}

	for _, check := range []func() error{f.check, f.checkTLSFiles, f.checkPlainHTTP, f.checkPaths} {
		if err := check(); err != nil {
			t.Fatalf("check: %v", err)
		}
	}

	return f.resolved
}

// fullSettings answers a good value for each text setting of serve that is not
// sensitive, by flag. source is the source of the LDAP groups.
func fullSettings(t *testing.T, source string) map[string]string {
	t.Helper()

	out := companions(t, cli.ByFlag("tls-cert"))
	out["tls-cert"] = out["tls-key"]
	key := out["key-encryption-key-file"]

	maps.Copy(out, companions(t, cli.ByFlag("oidc-display-name")))
	maps.Copy(out, ldapCompanions("ldap-group-filter"))
	maps.Copy(out, map[string]string{
		"key-encryption-key-file":        key,
		"audit-checkpoints":              "true",
		"audit-signing-key-file":         key,
		"audit-verify-keys-file":         key,
		"ldap-provider":                  "directory",
		"ldap-groups":                    source,
		"ldap-group-member-of-attribute": "memberOf",
		"ldap-display-name":              "Directory",
		"ldap-ca-file":                   pemFile(t),
		"ldap-allowed-ranges":            "10.0.0.0/8",
		"stored-ldap-allowed-ranges":     "10.0.0.0/8",
		"ldap-subject":                   "entryUUID",
		"ldap-email-attribute":           "mail",
		"ldap-name-attribute":            "cn",
		"ldap-disabled-attribute":        "status",
		"ldap-disabled-values":           "off",
		"oidc-display-name":              "Corp",
		"oidc-scopes":                    "email",
		"public-url":                     "https://dustpan.example",
		"issuer-base-url":                "https://issuer.example",
		"branding-preset":                "blue",
		"installation":                   "acme",
		"instance-name":                  "one",
		"components":                     "api,worker",
		"log-level":                      "debug",
		"log-format":                     "text",
		"audit-chain":                    "on",
		"soft-delete-retention":          "24h",
		"plan-retention":                 "72h",
		"job-log-retention":              "72h",
		"audit-sink-allowed-ranges":      "10.0.0.0/8",
		"cas-allowed-ranges":             "10.0.0.0/8",
		"header-allowed-ranges":          "10.0.0.0/8",
		"git-host-allowed-ranges":        "10.0.0.0/8",
		"allowed-origins":                "https://console.example",
		"console-dir":                    builtConsole(t),
		"console-csp":                    "default-src 'self'",
		"console-frame-options":          "DENY",
		"console-content-type-options":   "nosniff",
		"console-hsts":                   "max-age=1",
		"blob-dir":                       "blobs",
		"blob-store":                     "s3://bucket",
		"s3-endpoint":                    "https://s3.example",
		"s3-region":                      "eu",
		"backup-target":                  "dir:/backups",
		"destination-ports":              "8443",
		"tls12-destinations":             "a.example:636",
		"trusted-proxies":                "10.0.0.0/8",
		"trusted-proxy-header":           "x-forwarded-for",
		"config":                         writeConfig(t, `{}`),
		"profile-provider-networks":      "vault.example:8200=*",
		"profile-ca-certificates":        caBundle(t),
		"ldap-disabled-mask":             "2",
	})

	return out
}

// builtConsole answers a directory that holds a console.
func builtConsole(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html>"), 0o600); err != nil {
		t.Fatalf("write the console: %v", err)
	}

	return dir
}

// TestAStartShowsOnlyAKnownForm gives the settings that accept a value of an
// unknown form both forms. The start accepts each, and shows only the known form.
func TestAStartShowsOnlyAKnownForm(t *testing.T) {
	t.Parallel()

	for flagName, forms := range map[string]struct{ known, unknown []string }{
		"console-content-type-options": {[]string{"nosniff", " NoSniff ", "off"}, []string{usageCanary, "nosniff " + usageCanary}},
		"console-frame-options":        {[]string{"DENY", "sameorigin", "OFF"}, []string{usageCanary, "DENY;" + usageCanary}},
		"console-hsts": {
			[]string{"max-age=1", "max-age=31536000; includeSubDomains; preload", "off"},
			[]string{
				usageCanary, "max-age=", "max-age=x", "max-age=12345678901", "max-age=1; " + usageCanary,
				"max-age=1; includeSubDomains; x=" + usageCanary, "includeSubDomains",
			},
		},
		"s3-region":      {[]string{"eu-west-1", "garage"}, []string{usageCanary + "/x", usageCanary + "+", "a b", "a.b"}},
		"oidc-client-id": {nil, []string{usageCanary, "app"}},
	} {
		for _, value := range forms.known {
			if got := shownAtStart(t, flagName, value); got != value {
				t.Errorf("--%s=%q shows %q, want the value", flagName, value, got)
			}
		}

		for _, value := range forms.unknown {
			if got := shownAtStart(t, flagName, value); got != "set" {
				t.Errorf("--%s=%q shows %q, want set", flagName, value, got)
			}
		}
	}
}

// shownAtStart answers what the log of a start with value for the flag shows.
func shownAtStart(t *testing.T, flagName, value string) string {
	t.Helper()

	values := companions(t, cli.ByFlag("oidc-client-id"))
	values["oidc-client-id"] = "app"
	values[flagName] = value

	for _, r := range checkedStart(t, flagArgs(values)) {
		if r.Setting.Flag == flagName {
			return r.Shown()
		}
	}

	return ""
}

// TestAWholeStartShowsAValueOnlyInItsLine starts serve until it listens, with a
// value for each setting that accepts one it cannot recognize, and for the
// directory of the console. The other walks stop before the server opens the
// console and the stores. Every address is a local one.
func TestAWholeStartShowsAValueOnlyInItsLine(t *testing.T) {
	fake := httptest.NewServer(newS3Fake(true))
	t.Cleanup(fake.Close)

	for _, s := range cli.ServeSettings() {
		if s.FreeText == "" && s.UnknownForm == "" {
			continue
		}

		t.Run(s.Flag, func(t *testing.T) {
			setServeEnv(t, testKeyBase64())
			setS3Env(t)
			t.Setenv("DUSTPAN_LDAP_BIND_PASSWORD", "reader-password")
			t.Setenv("DUSTPAN_OIDC_CLIENT_SECRET", "client-secret")

			dir := t.TempDir()
			values := map[string]string{
				"database": "sqlite:" + filepath.Join(
					dir,
					"a.db",
				),
				"listen":      "127.0.0.1:0",
				"console-dir": builtConsole(t),
				"public-url":  "http://127.0.0.1:8080",
			}

			switch {
			case strings.HasPrefix(s.Flag, "ldap-"):
				maps.Copy(values, ldapCompanions(s.Flag))
				values["ldap-url"] = "ldaps://127.0.0.1:1"
			case strings.HasPrefix(s.Flag, "oidc-"):
				values["oidc-issuer"], values["oidc-provider"] = "http://127.0.0.1:1", "corp"
				values["oidc-client-id"] = "app"
			case s.Flag == "s3-region":
				values["blob-store"], values["s3-endpoint"] = "s3://cmd-bucket/live", fake.URL
			default:
			}

			values[s.Flag] = usageCanary + "/x"
			if s.Flag == "blob-dir" {
				values[s.Flag] = filepath.Join(dir, usageCanary)
			}

			logs, err := startServerLogs(t, flagArgs(values)...)
			if err != nil {
				t.Errorf("serve = %v, want no error", err)
			}

			checkShownOnlyInItsLine(t, s, logs)
		})
	}
}

// TestAConsoleDirectoryIsCheckedBeforeTheLog proves that serve and dev refuse a
// directory that holds no console, before a line shows the path, with the error
// of the operating system and no path.
func TestAConsoleDirectoryIsCheckedBeforeTheLog(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	empty := filepath.Join(t.TempDir(), usageCanary)
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatalf("make the directory: %v", err)
	}

	for name, path := range map[string]string{"no index.html": empty, "no directory": empty + "-2"} {
		for _, command := range []string{commandServe, "dev"} {
			setServeEnv(t, testKeyBase64())

			args := []string{command, "--console-dir=" + path, "--listen=127.0.0.1:0"}
			if command == commandServe {
				args = append(args, "--database=sqlite:"+filepath.Join(t.TempDir(), "a.db"))
			}

			output := placeOutput(t.Context(), args)
			checkPlace(t, command+" with "+name, output)

			if !strings.Contains(output, errConsoleDir.Error()+" (no such file or directory)") ||
				strings.Contains(output, `"msg":"setting"`) {
				t.Errorf("%s with %s = %s, want the reason and no log of the settings", command, name, output)
			}
		}
	}
}

// pemFile answers a file that holds a certificate.
func pemFile(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	writeHealthCertificate(t, filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))

	return filepath.Join(dir, "cert.pem")
}

// caBundle answers a good value of --profile-ca-certificates.
func caBundle(t *testing.T) string {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("make the key: %v", err)
	}

	var template x509.Certificate

	template.SerialNumber = big.NewInt(1)
	template.Subject.CommonName = "test"
	template.NotAfter = time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
	template.IsCA = true
	template.BasicConstraintsValid = true

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("make the certificate: %v", err)
	}

	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: der})

	return base64.StdEncoding.EncodeToString(block)
}

// TestADirectVariableNeedsNoFile proves that a start with the direct variable
// does not need the file of the _FILE form, which it does not read, and that the
// log then does not show the path. Without the variable the start stops.
func TestADirectVariableNeedsNoFile(t *testing.T) {
	for _, tc := range []struct{ setting, direct string }{
		{"DUSTPAN_ADMIN_TOKEN_FILE", "DUSTPAN_ADMIN_TOKEN"},
		{"DUSTPAN_KEY_ENCRYPTION_KEY_FILE", "DUSTPAN_KEY_ENCRYPTION_KEY"},
	} {
		t.Run(tc.setting, func(t *testing.T) {
			dir := t.TempDir()
			missing := filepath.Join(dir, usageCanary)

			t.Setenv("DUSTPAN_ADMIN_TOKEN", adminTestToken)
			t.Setenv("DUSTPAN_KEY_ENCRYPTION_KEY", testKeyBase64())
			t.Setenv(tc.setting, missing)

			args := []string{
				commandServe,
				"--database=sqlite:" + filepath.Join(dir, "a.db"),
				"--listen=" + busyAddress(t),
			}

			output := placeOutput(t.Context(), args)
			if !strings.Contains(output, "address already in use") || leak(output, usageCanary) != "" {
				t.Errorf("the start stops for a file that it does not read, or shows its path:\n%s", output)
			}

			t.Setenv("DUSTPAN_ADMIN_TOKEN", adminTestToken)
			t.Setenv("DUSTPAN_KEY_ENCRYPTION_KEY", testKeyBase64())
			t.Setenv(tc.direct, "")

			output = placeOutput(t.Context(), args)
			if !strings.Contains(output, "invalid ") || !strings.Contains(output, tc.setting) ||
				leak(output, usageCanary) != "" {
				t.Errorf("the start does not refuse the file that it reads:\n%s", output)
			}
		})
	}
}

// TestSQLiteURLIsRefusedBeforeAFile proves that a URL after sqlite: stops the
// server and the host command with its own reason, before they make a file.
func TestSQLiteURLIsRefusedBeforeAFile(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", adminTestToken)
	t.Setenv("DUSTPAN_KEY_ENCRYPTION_KEY", testKeyBase64())
	t.Chdir(t.TempDir())

	database := "--database=sqlite:" + rawDatabaseURL(usageCanary)

	for _, args := range [][]string{
		{commandServe, database, "--listen=127.0.0.1:0"},
		{"host", "create-temp-admin", database, "--reason=test", "alice"},
	} {
		output := placeOutput(t.Context(), args)
		checkPlace(t, args[0], output)

		if !strings.Contains(output, errSQLitePathURL.Error()) {
			t.Errorf("%s does not name the reason: %s", args[0], output)
		}
	}

	if entries, err := os.ReadDir("."); err != nil || len(entries) != 0 {
		t.Errorf("the commands made %v, %v, want no file", entries, err)
	}
}

// TestACommandHidesTheOperandAndTheDirectory gives a secret in the place of the
// steps file, of the first word and of the data directory of dev.
func TestACommandHidesTheOperandAndTheDirectory(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), usageCanary)
	if err := os.WriteFile(file, []byte(`[{"`+usageCanary+`": 1}]`), 0o600); err != nil {
		t.Fatalf("write the file: %v", err)
	}

	for name, args := range map[string][]string{
		"a first word":                {usageCanary},
		"a steps file":                {"job", "steps", "validate", "/none/" + usageCanary},
		"a directory of a steps file": {"job", "steps", "validate", "/none/" + usageCanary + "/steps.json"},
		"no steps file":               {"job", "steps", "validate", filepath.Join(filepath.Dir(file), usageCanary+"-2")},
		"a wrong steps file":          {"job", "steps", "validate", file},
		"a directory of dev":          {"dev", "--data-dir", "/dev/null/" + usageCanary},
		"a file for dev":              {"dev", "--data-dir", file},
		"a directory of dev reset":    {"dev", "reset", "--data-dir", "/dev/null/" + usageCanary},
		"no directory of dev reset":   {"dev", "reset", "--data-dir", "/none/" + usageCanary},
		"a file for dev reset":        {"dev", "reset", "--data-dir", file},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			output := placeOutput(t.Context(), args)
			checkPlace(t, name, output)

			if output == "" {
				t.Error("the command accepts the value")
			}
		})
	}
}

// TestAStartChecksEachSetting starts serve with a good value for each text
// setting, and fails for a setting that no check marked: its log line would
// show only set. A new setting with no value here, or with no check and no
// WithFreeText, fails.
func TestAStartChecksEachSetting(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte(adminTestToken), 0o600); err != nil {
		t.Fatalf("write the token: %v", err)
	}

	texts := textSettings()

	for _, s := range texts {
		if s.Flag == "" && strings.HasSuffix(s.Env, "_FILE") {
			t.Setenv(s.Env, token)
		}
	}

	checked := map[string]bool{}

	for _, source := range []string{"search", "memberOf"} {
		for _, r := range checkedStart(t, flagArgs(fullSettings(t, source))) {
			checked[settingID(r.Setting)] = checked[settingID(r.Setting)] || r.Checked() && r.Shown() != ""
		}
	}

	for _, s := range texts {
		// The start never recognizes a client ID, so its value never shows.
		if want := s.Flag != "oidc-client-id"; checked[settingID(s)] != want {
			t.Errorf("the mark of %s is wrong, or the test gives it no value", settingID(s))
		}
	}
}

// textSettings answers each setting of serve that holds a text and is not a
// secret.
func textSettings() []*cli.Setting {
	return slices.DeleteFunc(slices.Clone(cli.ServeSettings()), func(s *cli.Setting) bool {
		return s.Sensitive || s.Kind != cli.KindString
	})
}

// TestASettingThatTheStartDoesNotReadIsNotShown gives a start of the whole
// server a wrong value of a setting that its other settings turn off. No check
// reads the value, so the log must show it as set.
func TestASettingThatTheStartDoesNotReadIsNotShown(t *testing.T) {
	t.Parallel()

	for flagName, groups := range map[string]string{
		"oidc-provider": "off", "ldap-group-base-dn": "off", "ldap-group-filter": "off",
		"ldap-group-member-attribute": "memberOf", "ldap-group-member-of-attribute": "search",
		"ldap-group-name-attribute": "off",
	} {
		t.Run(flagName, func(t *testing.T) {
			t.Parallel()

			values := companions(t, cli.ByFlag("ldap-group-filter"))
			values["ldap-groups"] = groups
			values["ldap-group-filter"] = "(cn=*)"
			values["ldap-group-member-of-attribute"] = "memberOf"
			values[flagName] = badText

			for _, r := range checkedStart(t, flagArgs(values)) {
				if r.Setting.Flag == flagName && r.Shown() != "set" {
					t.Errorf("--%s shows %q, want set", flagName, r.Shown())
				}
			}
		})
	}
}

// TestAReloadHidesAPathThatItDidNotOpen proves that a reload shows a new path
// as set in its log and in its audit entry, and keeps the old one, which the
// start opened.
func TestAReloadHidesAPathThatItDidNotOpen(t *testing.T) {
	t.Parallel()

	const good = `{"listen": "127.0.0.1:0"}`

	fx := newReloadFixture(t, good, nil)
	fx.write(t, `{"listen": "127.0.0.1:0", "key-encryption-key-file": "/`+usageCanary+`", "installation": "acme"}`)
	fx.r.reload(t.Context(), triggerPoll)

	entries := fx.store.appended()
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1: %s", len(entries), fx.logs.String())
	}

	shown := map[string]string{}
	for _, change := range entries[0].Changes {
		shown[change.Key] = change.New
	}

	if shown["key-encryption-key-file"] != "set" || shown["installation"] != "acme" {
		t.Errorf("the entry shows %v, want set and acme", shown)
	}

	if form := leak(fx.logs.String(), usageCanary); form != "" {
		t.Errorf("the log shows %s of the path: %s", form, fx.logs.String())
	}
}
