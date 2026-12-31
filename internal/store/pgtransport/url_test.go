package pgtransport_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/internal/store/pgtransport"
)

// urlCanary is the part of a password that no error may show.
const urlCanary = "canary-7f3a"

// rawURL answers a database URL that holds password with no encoding.
func rawURL(password string) string {
	const placeholder = "placeholder"

	return strings.Replace(fakecred.URL("postgres", "app", placeholder, "db.example", "app"), placeholder, password, 1)
}

// leakURL answers the form of value that text holds, or "".
func leakURL(text, value string) string {
	sum := sha256.Sum256([]byte(value))

	for form, want := range map[string]string{
		"the value":             value,
		"its last 8 characters": value[max(0, len(value)-8):],
		"its SHA-256":           hex.EncodeToString(sum[:]),
	} {
		if strings.Contains(text, want) {
			return form
		}
	}

	return ""
}

// unclearURLs answers hostile URLs. In each, a part of a password can become
// the host, the port, the database name or a setting.
func unclearURLs() map[string]string {
	return map[string]string{
		"an @ before the rest of the password": rawURL("x@" + urlCanary),
		"an @ after the start of the password": rawURL(urlCanary + "@x"),
		"two @ in the password":                rawURL("x@" + urlCanary + "@y"),
		"a / in the password":                  rawURL("12/" + urlCanary),
		"a ? in the password":                  rawURL("12?" + urlCanary),
		"a # in the password":                  rawURL("12#" + urlCanary),
		"a space in the password":              rawURL("12 " + urlCanary),
		"a line break in the password":         rawURL("12\r\n" + urlCanary),
		"a % with no digits in the password":   rawURL("%zz" + urlCanary),
		"a text in the place of the port":      "postgres://db.example:" + urlCanary + "/app",
		"an open bracket":                      "postgres://[::1" + urlCanary + "/app",
		"a text after the bracket":             "postgres://[::1]" + urlCanary + "/app",
		"a name in brackets":                   "postgres://[" + urlCanary + "]/app",
		"an @ in the query with no path":       "postgres://db.example?user=me@" + urlCanary,
		"no scheme":                            urlCanary,
		"a quote in the host":                  "postgres://db\"" + urlCanary + "/app",
		"a ! in the host":                      "postgres://" + urlCanary + "!/app",
		"a * in the host":                      "postgres://" + urlCanary + "*:5432/app",
		"an encoded = in the host":             "postgres://app@db.example%26password%3D" + urlCanary + "/app",
		"an encoded ? in the host":             "postgres://app@db.example%3Fpassword" + urlCanary + "/app",
	}
}

// TestCheckURLRefusesAnUnclearURL sends each hostile URL to CheckURL and to
// ParseConfig. Each refuses it, and no error shows a part of it.
func TestCheckURLRefusesAnUnclearURL(t *testing.T) {
	t.Parallel()

	for name, raw := range unclearURLs() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, parseErr := pgtransport.ParseConfig(raw)

			for _, err := range []error{pgtransport.CheckURL(raw), parseErr} {
				if !errors.Is(err, pgtransport.ErrUnclear) {
					t.Fatalf("err = %v, want ErrUnclear", err)
				}

				if strings.Contains(err.Error(), urlCanary) || !strings.Contains(err.Error(), "encode @ as %40") {
					t.Errorf("err = %q, want the fix and no part of the URL", err)
				}
			}
		})
	}
}

// TestCheckURLNamesTheMissingMark sends URLs with a setting before the ?. The
// driver and net/url agree on each one, and a connection error would show the
// password as a part of the user name, of the host or of the name of the database.
func TestCheckURLNamesTheMissingMark(t *testing.T) {
	t.Parallel()

	for name, raw := range map[string]string{
		"& in the user name":         "postgres://app&password=" + urlCanary + "@db.example/app",
		"; in the user name":         "postgres://app;password=" + urlCanary + "@db.example/app",
		"a setting as the user name": "postgres://password=" + urlCanary + "@db.example/app",
		"settings as the user name":  "postgres://user=app;password=" + urlCanary + "@db.example/app",
		"settings and a port":        "postgres://password=" + urlCanary + "&port:5432@db.example/app",
		"a user name and no path":    "postgres://password=" + urlCanary + "@db.example?sslmode=disable",
		"& after the host":           "postgres://app@db.example&password=" + urlCanary + "/app?sslmode=disable",
		"; after the host":           "postgres://app@db.example;password=" + urlCanary + "/app?sslmode=disable",
		"& after the port":           "postgres://app@db.example:5432&password=" + urlCanary + "/app",
		"no path":                    "postgres://app@db.example&password=" + urlCanary,
		"a setting as the host":      "postgres://host=db.example&password=" + urlCanary + "/app",
		"settings as a list":         "postgres://user=app,password=" + urlCanary + ",host=db.example/app",
		"& in the place of ?":        "postgres://app@db.example/app&password=" + urlCanary,
		"& before the ?":             "postgres://app@db.example/app&password=" + urlCanary + "?sslmode=disable",
		"; before the ?":             "postgres://app@db.example/app;password=" + urlCanary,
		"no mark":                    "postgres://app@db.example/app/password=" + urlCanary,
		"an encoded ? in the path":   "postgres://app@db.example/app%3Fpassword=" + urlCanary,
		"an encoded ? after a &":     "postgres://app@db.example/app%3Fsslmode&password=" + urlCanary,
		"an IPv6 host and a setting": "postgres://app@[::1]&password=" + urlCanary + "/app",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, parseErr := pgtransport.ParseConfig(raw)

			for _, err := range []error{pgtransport.CheckURL(raw), parseErr} {
				if !errors.Is(err, pgtransport.ErrSettingPlace) || strings.Contains(err.Error(), urlCanary) ||
					!strings.Contains(err.Error(), "write ? before the first setting") {
					t.Errorf("err = %v, want ErrSettingPlace with the fix and no part of the URL", err)
				}
			}
		})
	}
}

// TestParseConfigHidesARowOfTheDriver sends the URLs that an earlier, stricter
// check refused and that CheckURL leaves to the driver. The driver refuses each
// one, and the error shows no part of it.
func TestParseConfigHidesARowOfTheDriver(t *testing.T) {
	t.Parallel()

	for name, raw := range map[string]string{
		"a port of zero":            "postgres://db.example:0/app?application_name=" + urlCanary,
		"a port that is too large":  "postgres://db.example:65536/app?application_name=" + urlCanary,
		"a second ? in the value":   "postgres://app@db.example/app?sslmode=disable?password=" + urlCanary,
		"a query item with no text": "postgres://db.example/app?password&application_name=" + urlCanary,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := pgtransport.ParseConfig(raw)
			if !errors.Is(err, pgtransport.ErrDriver) || strings.Contains(err.Error(), urlCanary) {
				t.Errorf("err = %v, want ErrDriver and no part of the URL", err)
			}
		})
	}
}

// TestCheckURLKeepsAnEncodedName proves that an encoded name of a user and of a
// database passes: a person who writes the encoding means the character.
func TestCheckURLKeepsAnEncodedName(t *testing.T) {
	t.Parallel()

	cfg, err := pgtransport.ParseConfig("postgres://a%26b%3Bc%3Dd%40e@db.example/a%26b%3Bc%3Dd%3Fe%40f")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}

	if got := cfg.ConnConfig.Database; got != "a&b;c=d?e@f" {
		t.Errorf("database = %q, want a&b;c=d?e@f", got)
	}

	if got := cfg.ConnConfig.User; got != "a&b;c=d@e" {
		t.Errorf("user = %q, want a&b;c=d@e", got)
	}
}

// TestCheckURLKeepsAPasswordWithASettingMark proves that a plain &, ; and = in
// the password pass, also after a second :, and that the driver reads the same
// password.
func TestCheckURLKeepsAPasswordWithASettingMark(t *testing.T) {
	t.Parallel()

	for _, password := range []string{
		"a&b", "a;b", "a=b", "=", "abc==", "&password=x", "endpoint=x;y", "a:b=c&d;e",
	} {
		cfg, err := pgtransport.ParseConfig(rawURL(password))
		if err != nil {
			t.Errorf("ParseConfig refuses a password with a &, a ; or a =: %v", err)

			continue
		}

		conn := cfg.ConnConfig
		if conn.Password != password || conn.User != "app" || conn.Host != "db.example" || conn.Database != "app" {
			t.Errorf("the driver reads another login, host or database for the password %q", password)
		}
	}
}

// TestCheckURLNamesTheQuery proves that a query that does not parse gets the
// reason of the query, with the correction, and no part of the URL.
func TestCheckURLNamesTheQuery(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{
		"postgres://db.example/app?application_name=a;b=" + urlCanary,
		"postgres://db.example/app?application_name=%zz" + urlCanary,
		"postgres://app@db.example/app??password=" + urlCanary,
		"postgres://app@db.example/app?x?password=" + urlCanary,
		"postgres://app@db.example?/app?password=" + urlCanary,
		"postgres://db.example/app?" + urlCanary,
		"postgres://db.example/app?=" + urlCanary,
		"postgres://db.example/app?application_name=a#" + urlCanary,
		"postgres://db.example/app?application_name=" + urlCanary + " ",
		"postgres://db.example/app?application_name=" + urlCanary + "\n",
	} {
		_, parseErr := pgtransport.ParseConfig(raw)

		for _, err := range []error{pgtransport.CheckURL(raw), parseErr} {
			if !errors.Is(err, pgtransport.ErrQuery) || !strings.Contains(err.Error(), "%3B") ||
				strings.Contains(err.Error(), urlCanary) {
				t.Errorf("err = %v, want ErrQuery with the fix and no part of the URL", err)
			}
		}
	}
}

// TestCheckURLAcceptsOnlyOneReading joins parts of URLs in each order. For each
// URL that CheckURL and the driver accept, the driver must read the user, the
// password, the first host and the database as net/url does.
func TestCheckURLAcceptsOnlyOneReading(t *testing.T) {
	t.Parallel()

	parts := []string{"a", "@", ":", "/", "?", "#", "=", "&", ";", "%40", "1", "b", ","}
	accepted := 0

	var walk func(text string, depth int)

	walk = func(text string, depth int) {
		if depth == 0 {
			accepted += checkOneReading(t, "postgres://"+text)

			return
		}

		for _, part := range parts {
			walk(text+part, depth-1)
		}
	}

	for depth := range 5 {
		walk("a", depth)
		walk("a:b", depth)
	}

	if accepted == 0 {
		t.Error("the walk has no URL that both accept")
	}
}

// checkOneReading compares the two readings of raw, and answers 1 when CheckURL
// and the driver accept it.
func checkOneReading(t *testing.T, raw string) int {
	t.Helper()

	cfg, err := pgtransport.ParseConfig(raw)
	if err != nil {
		return 0
	}

	// net/url does not know a list of hosts.
	one, _, _ := strings.Cut(raw, ",")
	if one != raw {
		return 1
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		t.Errorf("net/url does not parse %q: %v", raw, err)

		return 1
	}

	password, _ := parsed.User.Password()
	got, want := []string{cfg.ConnConfig.Password}, []string{password}

	// The driver fills an empty part with its default.
	if host := parsed.Hostname(); host != "" {
		got, want = append(got, cfg.ConnConfig.Host), append(want, host)
	}

	if name := parsed.User.Username(); name != "" {
		got, want = append(got, cfg.ConnConfig.User), append(want, name)
	}

	if name := strings.TrimPrefix(parsed.Path, "/"); name != "" {
		got, want = append(got, cfg.ConnConfig.Database), append(want, name)
	}

	if !slices.Equal(got, want) {
		t.Errorf("the driver reads %q as %q, and net/url as %q", raw, got, want)
	}

	return 1
}

// TestCheckURLKeepsAClearURL proves that the rules accept each form that the
// driver documents.
func TestCheckURLKeepsAClearURL(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{
		fakecred.URL("postgres", "app", "p@ss/w?rd#1 %", "db.example", "app"),
		fakecred.URL("postgresql", "app", "a:b", "db.example:5432", "app"),
		"postgres://app@db_1.example/app",
		"postgres://db.example",
		"postgres://a.example:5432,b.example:5433/app?target_session_attrs=read-write",
		"postgres://[2001:db8::1]:5432/app",
		"postgres://[::1]/app",
		"postgres:///app?host=/var/run/postgresql",
		"postgres://db.example/app?sslmode=verify-full&application_name=a%20b",
		"postgres://db.example/app?user=me@corp.example",
		"postgres://app@db.example?user=me@corp.example",
		"postgres://db.example/app?application_name=a@b",
		"postgres://db.example/app?application_name=a&",
		"postgres://db.example:/app",
		"postgres://:5432/app",
		"postgres://db.example,/app",
		"postgres://[fe80::1%25eth0]/app",
		"postgres://dätenbank.example/app",
	} {
		if err := pgtransport.CheckURL(raw); err != nil {
			t.Errorf("CheckURL refuses the clear URL %q: %v", raw, err)
		}
	}
}

// TestParseConfigHidesTheTextOfTheDriver gives the driver a clear URL that it
// refuses. The driver puts the URL in its error, and ParseConfig does not.
func TestParseConfigHidesTheTextOfTheDriver(t *testing.T) {
	t.Parallel()

	for name, raw := range map[string]string{
		"a bad sslmode":  "postgres://db.example/app?sslmode=" + urlCanary,
		"a second =":     "postgres://db.example/app?application_name=a=" + urlCanary,
		"a missing file": "postgres://db.example/app?sslmode=verify-full&sslrootcert=/none/" + urlCanary,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := pgtransport.ParseConfig(raw)
			if !errors.Is(err, pgtransport.ErrDriver) {
				t.Fatalf("err = %v, want ErrDriver", err)
			}

			if form := leakURL(err.Error(), urlCanary); form != "" {
				t.Errorf("the error shows %s of the URL: %v", form, err)
			}

			if errors.Is(err, os.ErrNotExist) && !strings.Contains(err.Error(), "no such file") {
				t.Errorf("err = %v, want the cause of the operating system", err)
			}
		})
	}
}
