package gitwire_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/gitwire"
)

// TestNewCredentialRefusesBadValues sends each bad value straight at the
// constructor of a credential.
func TestNewCredentialRefusesBadValues(t *testing.T) {
	t.Parallel()

	secret := fakeSecret()

	type row struct {
		name   string
		host   string
		user   string
		secret string
	}

	rows := []row{
		{"empty host", "", fakeUser, secret},
		{"empty user name", fakeHost, "", secret},
		{"empty secret", fakeHost, fakeUser, ""},
		{"all empty", "", "", ""},
		{"user name with a colon", fakeHost, "fetch:er", secret},
		{"user name that is a colon", fakeHost, ":", secret},
		{"user name that ends with a colon", fakeHost, fakeUser + ":", secret},
	}

	for _, c := range []struct {
		name string
		char string
	}{
		{"CR", "\r"},
		{"LF", "\n"},
		{"CR LF", "\r\n"},
		{"NUL", "\x00"},
		{"DEL", "\x7f"},
		{"tab", "\t"},
		{"ESC", "\x1b"},
		{"unit separator", "\x1f"},
	} {
		for _, place := range []struct {
			name string
			put  func(s string) string
		}{
			{"at the start of", func(s string) string { return c.char + s }},
			{"in", func(s string) string { return s[:3] + c.char + s[3:] }},
			{"at the end of", func(s string) string { return s + c.char }},
		} {
			rows = append(rows,
				row{c.name + " " + place.name + " the host", place.put(fakeHost), fakeUser, secret},
				row{c.name + " " + place.name + " the user name", fakeHost, place.put(fakeUser), secret},
				row{c.name + " " + place.name + " the secret", fakeHost, fakeUser, place.put(secret)},
			)
		}
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cred, err := gitwire.NewCredential(tc.host, tc.user, []byte(tc.secret))
			if !errors.Is(err, gitwire.ErrInvalid) {
				t.Fatalf("NewCredential = %v, want ErrInvalid", err)
			}

			assertNoSecret(t, err)

			if got := cred.String(); got != new(gitwire.Credential).String() {
				t.Fatalf("NewCredential returned the credential %q with an error", got)
			}
		})
	}
}

// TestNewCredentialTakesValidValues checks values that are valid: a secret
// with a colon, with a space and with bytes that are not ASCII.
func TestNewCredentialTakesValidValues(t *testing.T) {
	t.Parallel()

	for _, secret := range []string{fakeSecret(), "a:b:c", "with space", "pässwörd", "\xff\xfe", " "} {
		cred, err := gitwire.NewCredential(fakeHost+":8443", "x-access-token", []byte(secret))
		if err != nil {
			t.Fatalf("NewCredential with the secret %q = %v", secret, err)
		}

		if got := cred.String(); got != "credential for "+fakeHost+":8443" {
			t.Fatalf("String = %q", got)
		}
	}
}

// TestCredentialNeverPrintsTheSecret formats a credential, a pointer to it
// and a request that holds it with each verb that a caller could use.
func TestCredentialNeverPrintsTheSecret(t *testing.T) {
	t.Parallel()

	cred := testCredential(t, fakeHost)
	req := requestFor(t, gitwire.SHA1)
	req.Credential = cred

	values := map[string]any{
		"credential": *cred, "pointer": cred, "request": req, "pointer to request": &req,
		"slice": []gitwire.Credential{*cred}, "map": map[string]*gitwire.Credential{"c": cred},
		"struct": struct{ C gitwire.Credential }{C: *cred},
	}

	for name, value := range values {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x", "%X", "% x", "%T", "%p", "%10.3v"} {
			t.Run(name+" "+verb, func(t *testing.T) {
				t.Parallel()

				assertTextHasNoSecret(t, fmt.Sprintf(verb, value))
			})
		}
	}

	t.Run("print functions", func(t *testing.T) {
		t.Parallel()

		assertTextHasNoSecret(t, fmt.Sprint(*cred, cred, req))
		assertTextHasNoSecret(t, fmt.Sprintln(*cred, cred, req))
		assertTextHasNoSecret(t, fmt.Errorf("fetch with %v and %v: %w", *cred, req, io.EOF).Error())
	})

	t.Run("JSON", func(t *testing.T) {
		t.Parallel()

		for _, value := range values {
			out, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}

			assertTextHasNoSecret(t, string(out))
		}
	})

	want := "credential for " + fakeHost
	if got := fmt.Sprintf("%v|%s|%#v", *cred, cred, *cred); got != want+"|"+want+"|"+want {
		t.Fatalf("the text of a credential = %q, want its host only", got)
	}
}

// TestCredentialNeverLogsTheSecret logs a credential, a pointer to it and a
// request that holds it with the text handler and the JSON handler.
func TestCredentialNeverLogsTheSecret(t *testing.T) {
	t.Parallel()

	cred := testCredential(t, fakeHost)
	req := requestFor(t, gitwire.SHA1)
	req.Credential = cred

	var text, structured bytes.Buffer

	handlers := map[string]slog.Handler{
		"text": slog.NewTextHandler(&text, nil),
		"JSON": slog.NewJSONHandler(&structured, nil),
	}

	for _, handler := range handlers {
		logger := slog.New(handler).With(slog.Any("with", *cred), slog.Any("with_pointer", cred))

		logger.Info("fetch", slog.Any("credential", *cred), slog.Any("pointer", cred), slog.Any("request", req),
			slog.Any("pointer_to_request", &req),
			slog.Group("group", slog.Any("credential", *cred), slog.Any("pointer", cred)),
			slog.Any("slice", []gitwire.Credential{*cred}), slog.String("text", cred.String()))
		logger.Error("fetch failed", slog.Any("error", fmt.Errorf("with %v: %w", cred, io.ErrUnexpectedEOF)))
	}

	for name, out := range map[string]string{"text": text.String(), "JSON": structured.String()} {
		assertTextHasNoSecret(t, out)

		if !strings.Contains(out, "credential for "+fakeHost) {
			t.Fatalf("the %s log does not name the host of the credential:\n%s", name, out)
		}
	}
}
