package passwordref_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/passwordref"
	"opendustpan.org/opendustpan/internal/secretfile"
)

// groupReadable is a file mode that the group can read.
const groupReadable os.FileMode = 0o640

// directory is the URL of the directory of the entries of the tests.
const directory = "ldaps://ldap.example.org"

// errUnset is the error of an environment that clears no variable.
var errUnset = errors.New("the variable stays")

// environment returns an Environment over vars.
func environment(vars map[string]string) passwordref.Environment {
	return passwordref.Environment{
		Lookup: func(name string) (string, bool) {
			v, ok := vars[name]

			return v, ok
		},
		Unset: func(name string) error {
			delete(vars, name)

			return nil
		},
	}
}

// entries returns an entry for directory of each reference of refs.
func entries(refs ...string) []string {
	out := make([]string, len(refs))
	for i, ref := range refs {
		out[i] = directory + "=" + ref
	}

	return out
}

// mustNew returns the Allowlist of refs for directory over vars.
func mustNew(t *testing.T, vars map[string]string, refs ...string) *passwordref.Allowlist {
	t.Helper()

	a, err := passwordref.New(entries(refs...), environment(vars))
	if err != nil {
		t.Fatalf("new allowlist: %v", err)
	}

	return a
}

// writeFile writes a private file with text and returns its path.
func writeFile(t *testing.T, dir, name, text string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}

	return path
}

// TestCheckRefusesHostileReferences sends references of a wrong form.
func TestCheckRefusesHostileReferences(t *testing.T) {
	t.Parallel()

	for _, ref := range []string{
		"", "BIND", "env:", "file:", "ENV:BIND", " env:BIND", "env:BIND ", "env:A=B", "env:A-B", "env:1A", "env:Ä",
		"env:" + strings.Repeat("A", 129), "env:A\nB", "exec:/bin/sh", "vault:secret/ldap",
		"env:DUSTPAN_DATABASE", "env:DUSTPAN_LDAP_BIND_PASSWORD", "env:dustpan_database",
		"env:DUSTPAN_LDAP_PASSWORD_", "env:dustpan_ldap_password_x",
		"file:secret", "file:./secret", "file:/", "file:/run/../etc/shadow", "file:/run//secret", "file:/run/secret/",
		"file:/run/./secret", "file:/run/\u202esecret", "file:/run/a\x00b", "file:/run/\xff", "file:///run/secret",
		"file:/" + strings.Repeat("a", passwordref.MaxRef),
	} {
		if err := passwordref.Check(ref); !errors.Is(err, passwordref.ErrRef) {
			t.Errorf("check %.60q: %v, want ErrRef", ref, err)
		}

		if _, err := passwordref.New(entries(ref), environment(nil)); !errors.Is(err, passwordref.ErrRef) {
			t.Errorf("new allowlist with %.60q: %v, want ErrRef", ref, err)
		}
	}

	for _, ref := range []string{"env:BIND", "env:_a1", "env:DUSTPAN_LDAP_PASSWORD_CORP", "file:/run/secrets/ldap"} {
		if err := passwordref.Check(ref); err != nil {
			t.Errorf("check %q: %v", ref, err)
		}
	}
}

// TestNewRefusesTheList refuses a double reference, a long list and a variable
// that stays in the environment.
func TestNewRefusesTheList(t *testing.T) {
	t.Parallel()

	twice := []string{"ldaps://a.example=env:A", "LDAPS://A.example.:636/=env:A"}
	if _, err := passwordref.New(twice, environment(nil)); !errors.Is(err, passwordref.ErrEntry) {
		t.Errorf("double entry: %v, want ErrEntry", err)
	}

	long, listed := slices.Repeat(entries("env:A"), passwordref.MaxEntries+1), map[string]string{"A": "value-of-a"}
	if _, err := passwordref.New(long, environment(listed)); err == nil || !strings.Contains(err.Error(), "limit") ||
		len(listed) != 0 {
		t.Errorf("long list: %v, and %d variables stay; want the limit and none", err, len(listed))
	}

	stuck := environment(map[string]string{"A": "value-of-a"})
	stuck.Unset = func(string) error { return errUnset }

	_, err := passwordref.New(entries("env:A"), stuck)
	if !errors.Is(err, errUnset) || strings.Contains(err.Error(), "value-of-a") {
		t.Errorf("variable that stays: %v, want the cause and no value", err)
	}

	for _, bad := range []string{directory + "=bad", "env:A", "*=env:A", "=env:A"} {
		vars := map[string]string{"A": "value-of-a", "B": "value-of-b"}

		_, err := passwordref.New([]string{bad, directory + "=env:A", directory + "=env:B"}, environment(vars))
		if err == nil || len(vars) != 0 {
			t.Errorf("list with %q: %v, and %d variables stay; want an error and none", bad, err, len(vars))
		}
	}

	vars := map[string]string{"A": "value-of-a"}
	if _, err := passwordref.New([]string{"env:A"}, environment(vars)); err == nil || len(vars) != 0 {
		t.Errorf("entry with no directory: %v, and %d variables stay; want an error and none", err, len(vars))
	}
}

// TestNewRefusesHostileDirectories refuses each entry that does not name one
// directory, with the form in the error and no part of the entry.
func TestNewRefusesHostileDirectories(t *testing.T) {
	t.Parallel()

	for _, before := range []string{
		"", "secret-host.example=", "ldaps://=", "*=", "ldaps://*=", "ldaps://*.secret-host.example=",
		"ldaps://secret-host.*=", "https://secret-host.example=", "//secret-host.example=",
		"ldaps://user:secret-host@a.example=", "ldaps://secret-host.example/dc=org=",
		"ldaps://secret-host.example?x=", "ldaps://secret-host.example#x=", "ldaps://secret-host.example:0=",
		"ldaps://secret-host.example:65536=", "ldaps://secret-host.example:*=", "ldaps://secret-höst.example=",
		"ldaps://-secret-host.example=", "ldaps://secret-host..example=", "ldaps://[fe80::1%25eth0]=",
		"ldaps://secret-host.example,ldaps://b.example=", "ldaps://" + strings.Repeat("a.", 127) + "a=",
		"ldaps://" + strings.Repeat("a", 64) + ".example=",
	} {
		_, err := passwordref.New([]string{before + "env:A"}, environment(nil))
		if !errors.Is(err, passwordref.ErrEntry) || !strings.Contains(err.Error(), "<directory URL>=<reference>") {
			t.Errorf("entry %.60q: %v, want ErrEntry with the form", before, err)
		}

		if err != nil && strings.Contains(err.Error(), "secret-h") {
			t.Errorf("entry %.60q: the error holds a part of the entry: %v", before, err)
		}
	}
}

// TestPasswordOnlyForItsDirectory gives a listed password only to the directory
// of its entry: the scheme, the host and the port must agree.
func TestPasswordOnlyForItsDirectory(t *testing.T) {
	t.Parallel()

	path := writeFile(t, t.TempDir(), "a=b", "value-of-file")
	file := "file:" + path

	a, err := passwordref.New([]string{
		"ldaps://corp.example=env:CORP", "ldaps://Corp2.Example.:636/=env:CORP", "ldaps://corp.example:1636=env:PORT",
		"ldap://corp.example:389=env:START", "ldaps://[2001:DB8:0::1]=" + file,
	}, environment(map[string]string{"CORP": "value-of-corp", "PORT": "value-of-port", "START": "value-of-start"}))
	if err != nil {
		t.Fatalf("new allowlist: %v", err)
	}

	for _, tc := range []struct{ url, ref, want string }{
		{"ldaps://corp.example", "env:CORP", "value-of-corp"},
		{"LDAPS://CORP.example.:0636", "env:CORP", "value-of-corp"},
		{"ldaps://corp2.example", "env:CORP", "value-of-corp"},
		{"ldaps://corp.example:1636", "env:PORT", "value-of-port"},
		{"ldap://corp.example", "env:START", "value-of-start"},
		{"ldaps://[2001:db8::1]:636", file, "value-of-file"},
	} {
		if p, err := a.Password(tc.url, tc.ref); err != nil || p.Reveal() != tc.want || !a.Allows(tc.url, tc.ref) {
			t.Errorf("%s with %s: %v, want its password", tc.url, tc.ref, err)
		}
	}

	for _, tc := range []struct{ url, ref string }{
		{"ldaps://evil.example", "env:CORP"},
		{"ldap://corp.example", "env:CORP"},
		{"ldap://corp.example:636", "env:CORP"},
		{"ldaps://corp.example:389", "env:CORP"},
		{"ldaps://corp.example:1636", "env:CORP"},
		{"ldaps://corp.example", "env:PORT"},
		{"ldaps://corp.example", "env:START"},
		{"ldaps://sub.corp.example", "env:CORP"},
		{"ldaps://corp.example.evil.example", "env:CORP"},
		{"ldaps://corp.example@evil.example", "env:CORP"},
		{"ldaps://corp.example/dc=x", "env:CORP"},
		{"corp.example", "env:CORP"},
		{"", "env:CORP"},
		{"ldaps://[2001:db8::2]", file},
	} {
		p, err := a.Password(tc.url, tc.ref)
		if !errors.Is(err, passwordref.ErrOtherDirectory) || p.Reveal() != "" || a.Allows(tc.url, tc.ref) {
			t.Errorf("%s with %s: %v, want ErrOtherDirectory and no value", tc.url, tc.ref, err)
		}
	}
}

// TestNoPrintHoldsAPassword prints an Allowlist, and a struct that holds one, with
// each verb and with both log handlers.
func TestNoPrintHoldsAPassword(t *testing.T) {
	t.Parallel()

	a := mustNew(t, map[string]string{"BIND": "value-of-bind"}, "env:BIND")
	holder := struct{ list passwordref.Allowlist }{list: *a}

	var out bytes.Buffer

	for _, v := range []any{a, *a, holder, &holder} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			fmt.Fprintf(&out, verb, v)
		}

		slog.New(slog.NewTextHandler(&out, nil)).Info("list", slog.Any("value", v))
		slog.New(slog.NewJSONHandler(&out, nil)).Info("list", slog.Any("value", v))
	}

	for _, secret := range []string{"value-of-bind", hex.EncodeToString([]byte("value-of-bind"))} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("a print holds the password: %s", out.String())
		}
	}
}

// TestVariable reads a listed variable at the start only.
func TestVariable(t *testing.T) {
	t.Parallel()

	vars := map[string]string{"BIND": " pass word ", "OTHER": "other", "EMPTY": " ", "LINE": "a\nb", "BYTES": "a\xff"}
	vars["LONG"] = strings.Repeat("a", passwordref.MaxPassword+1)
	vars["LIMIT"] = strings.Repeat("a", passwordref.MaxPassword)
	a := mustNew(t, vars, "env:BIND", "env:EMPTY", "env:LINE", "env:BYTES", "env:LONG", "env:LIMIT", "env:MISSING")

	if len(vars) != 1 || vars["OTHER"] == "" {
		t.Errorf("%d variables stay, want only the one that is not listed", len(vars))
	}

	vars["BIND"] = "a later value"

	if p, err := a.Password(directory, "env:BIND"); err != nil || p.Reveal() != " pass word " {
		t.Errorf("listed variable: %v, want the value of the start", err)
	}

	if p, err := a.Password(directory, "env:LIMIT"); err != nil || len(p.Reveal()) != passwordref.MaxPassword {
		t.Errorf("value at the limit: %v", err)
	}

	for _, ref := range []string{"env:EMPTY", "env:LINE", "env:BYTES", "env:LONG", "env:MISSING"} {
		if p, err := a.Password(directory, ref); !errors.Is(err, passwordref.ErrNoPassword) || p.Reveal() != "" {
			t.Errorf("%s: %v, want ErrNoPassword and no value", ref, err)
		}
	}
}

// TestNotListed gives nothing for a reference that the operator did not list.
func TestNotListed(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	listed, other := writeFile(t, dir, "listed", "listed"), writeFile(t, dir, "other", "other")
	a := mustNew(t, map[string]string{"BIND": "bind", "OTHER": "other"}, "env:BIND", "file:"+listed)

	for _, list := range []*passwordref.Allowlist{a, nil, new(passwordref.Allowlist)} {
		for _, ref := range []string{"env:OTHER", "file:" + other, "env:bind", "BIND", listed, "file:" + dir, ""} {
			p, err := list.Password(directory, ref)
			if list.Allows(directory, ref) || !errors.Is(err, passwordref.ErrNotAllowed) || p.Reveal() != "" {
				t.Errorf("%q: %v, want ErrNotAllowed and no value", ref, err)
			}
		}
	}
}

// TestFile reads a listed file at each call.
func TestFile(t *testing.T) {
	t.Parallel()

	path := writeFile(t, t.TempDir(), "secret", "first\n")
	a := mustNew(t, nil, "file:"+path)

	for _, tc := range []struct{ text, want string }{
		{"first\n", "first"}, {"second\r\n", "second"}, {" third ", " third "},
	} {
		writeFile(t, filepath.Dir(path), "secret", tc.text)

		if p, err := a.Password(directory, "file:"+path); err != nil || p.Reveal() != tc.want {
			t.Errorf("file with %q: %v, want the text without the line ending", tc.text, err)
		}
	}
}

// TestFileRefusesHostileFiles gives each hostile file to a listed reference.
func TestFileRefusesHostileFiles(t *testing.T) {
	t.Parallel()

	dir, outside := t.TempDir(), writeFile(t, t.TempDir(), "secret", "from-outside")
	shared := writeFile(t, dir, "shared", "text-of-the-file")

	err := errors.Join(
		os.Symlink(outside, filepath.Join(dir, "link")),
		os.Mkdir(filepath.Join(dir, "directory"), 0o700),
		os.Chmod(shared, groupReadable),
	)
	if err != nil {
		t.Fatalf("make the files: %v", err)
	}

	for _, tc := range []struct {
		want       error
		name, text string
	}{
		{nil, "missing", ""},
		{nil, "link", ""},
		{secretfile.ErrNotRegular, "directory", ""},
		{secretfile.ErrPermissions, "shared", ""},
		{secretfile.ErrTooLarge, "huge", strings.Repeat("text-of-the-file", secretfile.MaxBytes)},
		{nil, "long", strings.Repeat("text-of-the-file", passwordref.MaxPassword)},
		{nil, "empty", "\n"},
		{nil, "two-lines", "text-of-the-file\n\n"},
		{nil, "bytes", "text-of-the-file\xff"},
	} {
		if tc.text != "" {
			writeFile(t, dir, tc.name, tc.text)
		}

		ref := "file:" + filepath.Join(dir, tc.name)

		p, err := mustNew(t, nil, ref).Password(directory, ref)
		if !errors.Is(err, passwordref.ErrNoPassword) || p.Reveal() != "" {
			t.Errorf("%s: %v, want ErrNoPassword and no value", tc.name, err)

			continue
		}

		if (tc.want != nil && !errors.Is(err, tc.want)) || strings.Contains(err.Error(), "text-of") ||
			strings.Contains(err.Error(), "from-outside") {
			t.Errorf("%s: %v, want %v and no text of the file", tc.name, err, tc.want)
		}
	}
}
