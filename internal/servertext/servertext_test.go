package servertext_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/servertext"
)

// fakeToken is not a real credential. It has the characters that the base64
// and the percent forms change.
const fakeToken = "fake/token+for~tests"

// jsonEscapes returns s with each character as a JSON escape.
func jsonEscapes(s string) string {
	var b strings.Builder
	for _, r := range s {
		fmt.Fprintf(&b, `\u%04x`, r)
	}

	return b.String()
}

// percentEscapes returns s with each byte as a percent escape.
func percentEscapes(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		fmt.Fprintf(&b, "%%%02x", c)
	}

	return b.String()
}

func TestRedactRemovesEachFormOfACredential(t *testing.T) {
	t.Parallel()

	nested, err := json.Marshal(jsonEscapes(fakeToken))
	if err != nil {
		t.Fatal(err)
	}

	half := len(fakeToken) / 2
	std, urlSafe := base64.StdEncoding, base64.URLEncoding

	for name, echo := range map[string]string{
		"plain":                      fakeToken,
		"after its scheme":           "Bearer " + fakeToken,
		"JSON escapes":               jsonEscapes(fakeToken),
		"JSON in JSON":               strings.Trim(string(nested), `"`),
		"escaped slash":              strings.ReplaceAll(fakeToken, "/", `\/`),
		"percent escapes":            percentEscapes(fakeToken),
		"query escape":               url.QueryEscape(fakeToken),
		"two percent layers":         url.QueryEscape(url.QueryEscape(fakeToken)),
		"split by line breaks":       fakeToken[:half] + "\r\n  " + fakeToken[half:],
		"split by JSON line breaks":  fakeToken[:half] + `\r\n\t` + fakeToken[half:],
		"split by a hidden rune":     fakeToken[:half] + "\u200b" + fakeToken[half:],
		"split by a hidden escape":   fakeToken[:half] + `\u200b` + fakeToken[half:],
		"split by percent breaks":    fakeToken[:half] + "%0d%0a" + fakeToken[half:],
		"base64":                     std.EncodeToString([]byte(fakeToken)),
		"base64 after a user":        std.EncodeToString([]byte("a:" + fakeToken)),
		"base64 after a longer user": std.EncodeToString([]byte("ab:" + fakeToken)),
		"base64 after no user":       std.EncodeToString([]byte(":" + fakeToken)),
		"URL base64":                 urlSafe.EncodeToString([]byte("user:" + fakeToken)),
		"base64 with percent":        url.QueryEscape(base64.RawStdEncoding.EncodeToString([]byte(fakeToken))),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := servertext.New("another-token", fakeToken).Redact("bad header <" + echo + ">, request req-0123")

			// The complete comparison also shows that no end of the credential stays.
			want := "bad header <" + servertext.Removed + ">, request req-0123"
			if name == "after its scheme" {
				want = strings.Replace(want, "<", "<Bearer ", 1)
			}

			if got != want {
				t.Errorf("Redact = %q, want %q", got, want)
			}
		})
	}
}

func TestRedactRemovesEachCredential(t *testing.T) {
	t.Parallel()

	got := servertext.New("first-token", "second-token").Redact("first-token,second-token,first-token")
	if want := strings.Repeat(","+servertext.Removed, 3)[1:]; got != want {
		t.Errorf("Redact = %q, want %q", got, want)
	}
}

// TestRedactKeepsUsualText shows that an empty or a short credential does not
// remove usual words, and that a text with escapes stays as it is.
func TestRedactKeepsUsualText(t *testing.T) {
	t.Parallel()

	const text = `400 Bad Request: auth.invalid: Bearer auth required at 100%: a\b \u12 %zz, request req-0123`

	for _, token := range []string{"", " ", "\u200b", "a", "auth", "invalid", "Bearer", fakeToken} {
		if got := servertext.New(token).Text(text); token != "auth" && got != text {
			t.Errorf("Text with the token %q = %q, want no change", token, got)
		}
	}

	if got := (&servertext.Filter{}).Text(text); got != text {
		t.Errorf("Text of the zero filter = %q", got)
	}
}

// TestRedactRemovesAShortCredentialAfterItsScheme shows the one place where the
// filter removes a short credential.
func TestRedactRemovesAShortCredentialAfterItsScheme(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]string{
		"bad header Bearer dev":     "bad header " + servertext.Removed,
		"bad header Bearer dev, no": "bad header " + servertext.Removed + ", no",
		"Bearer device not known":   "Bearer device not known",
		"the dev server refused":    "the dev server refused",
	} {
		if got := servertext.New("dev").Redact(text); got != want {
			t.Errorf("Redact(%q) = %q, want %q", text, got, want)
		}
	}
}

// TestTextCutsAfterTheRemoval puts the credential over the limit. A cut before
// the removal keeps its first part.
func TestTextCutsAfterTheRemoval(t *testing.T) {
	t.Parallel()

	before := strings.Repeat("x", servertext.MaxText-len(fakeToken)/2-1) + " "

	got := servertext.New(fakeToken).Text(before + fakeToken + strings.Repeat("y", servertext.MaxText))
	if strings.Contains(got, fakeToken[:4]) {
		t.Error("the text holds the first part of the credential")
	}

	if !strings.HasSuffix(got, servertext.Cut) || len(got) != servertext.MaxText+len(servertext.Cut) {
		t.Errorf("the text has %d bytes and no mark of the cut", len(got))
	}
}

func TestTextCutsAtARune(t *testing.T) {
	t.Parallel()

	got := servertext.New().Text("x" + strings.Repeat("\u00e9", servertext.MaxText))
	if want := "x" + strings.Repeat("\u00e9", servertext.MaxText/2-1) + servertext.Cut; got != want {
		t.Errorf("the text has %d bytes, want %d", len(got), len(want))
	}
}

func TestTextRemovesHiddenRunes(t *testing.T) {
	t.Parallel()

	if got := servertext.New().Text("a\x1b[2J\r\nb\u202ec\u2028d"); got != "a[2Jbcd" {
		t.Errorf("Text = %q", got)
	}
}
