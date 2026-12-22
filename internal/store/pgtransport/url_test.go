package pgtransport_test

import (
	"errors"
	"os"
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
		"a quote in the host":                  "postgres://db\"" + urlCanary + "/app",
		"a text in the place of the port":      "postgres://db.example:" + urlCanary + "/app",
		"a port of zero":                       "postgres://db.example:0/app?application_name=" + urlCanary,
		"a port that is too large":             "postgres://db.example:65536/app?application_name=" + urlCanary,
		"an empty host in a list":              "postgres://db.example,/app?application_name=" + urlCanary,
		"a port with no host":                  "postgres://:5432/app?application_name=" + urlCanary,
		"an open bracket":                      "postgres://[::1" + urlCanary + "/app",
		"a text after the bracket":             "postgres://[::1]" + urlCanary + "/app",
		"a name in brackets":                   "postgres://[" + urlCanary + "]/app",
		"a query item with no value":           "postgres://db.example/app?" + urlCanary,
		"a query item with no name":            "postgres://db.example/app?=" + urlCanary,
		"a bad encoding in the query":          "postgres://db.example/app?application_name=%zz" + urlCanary,
		"no scheme":                            urlCanary,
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

			if strings.Contains(err.Error(), urlCanary) {
				t.Errorf("the error shows a part of the URL: %v", err)
			}

			if errors.Is(err, os.ErrNotExist) && !strings.Contains(err.Error(), "no such file") {
				t.Errorf("err = %v, want the cause of the operating system", err)
			}
		})
	}
}
