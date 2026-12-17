package samlauth_test

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/samlauth"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestDecodeRefusals(t *testing.T) {
	t.Parallel()
	var deflated bytes.Buffer
	w, err := flate.NewWriter(&deflated, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("<a/>")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	huge := "<a>" + strings.Repeat("x", samlauth.MaxResponseBytes) + "</a>"
	tests := []struct{ name, value string }{
		{"empty", ""},
		{"not base64", "%%%not base64%%%"},
		{"url alphabet", strings.ReplaceAll(b64("<a>>>???</a>"), "+", "-")},
		{"line break", b64("<a/>")[:4] + "\n" + b64("<a/>")[4:]},
		{"more than the limit", b64(huge)},
		{"encoded text far over the limit", strings.Repeat("QUFB", samlauth.MaxResponseBytes)},
		{"deflate data", base64.StdEncoding.EncodeToString(deflated.Bytes())},
		{"plain text", b64("hello")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := samlauth.DecodeResponse(tt.value)
			if !errors.Is(err, samlauth.ErrInvalidResponse) {
				t.Fatalf("DecodeResponse error = %v (%d bytes), want ErrInvalidResponse", err, len(got))
			}
		})
	}
	t.Run("a plain document passes", func(t *testing.T) {
		t.Parallel()
		got, err := samlauth.DecodeResponse(b64("<a/>"))
		if err != nil || string(got) != "<a/>" {
			t.Fatalf("DecodeResponse = %q, %v", got, err)
		}
	})
}

func TestParseRefusals(t *testing.T) {
	t.Parallel()
	nested := func(n int) string {
		return strings.Repeat("<a>", n) + strings.Repeat("</a>", n)
	}
	tests := []struct{ name, doc string }{
		{"doctype", `<!DOCTYPE a><a/>`},
		{"external entity", `<!DOCTYPE a [<!ENTITY x SYSTEM "file:///etc/passwd">]><a>&x;</a>`},
		{"billion laughs", `<!DOCTYPE a [<!ENTITY l "lol"><!ENTITY l2 "&l;&l;&l;&l;">]><a>&l2;</a>`},
		{"depth 65", nested(65)},
		{"20001 tokens", "<a>" + strings.Repeat("<b/>", 10000) + "</a>"},
		{"processing instruction", `<a><?x y?></a>`},
		{"late xml declaration", `<a/><?xml version="1.0"?>`},
		{"stylesheet instruction", `<?xml-stylesheet href="x"?><a/>`},
		{"two roots", `<a/><b/>`},
		{"text outside the root", `<a/>x`},
		{"name with two colons", `<a:b:c xmlns:a="u"/>`},
		{"name with a leading colon", `<:a/>`},
		{"attribute with two colons", `<a x:y:z="1"/>`},
		{"other character set", `<?xml version="1.0" encoding="ISO-8859-1"?><a/>`},
		{"not well formed", `<a><b></a>`},
		{"no root", ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc, err := samlauth.ParseXML([]byte(tt.doc))
			if !errors.Is(err, samlauth.ErrInvalidResponse) {
				t.Fatalf("ParseXML error = %v (doc %v), want ErrInvalidResponse", err, doc != nil)
			}
		})
	}
	t.Run("depth 64 passes", func(t *testing.T) {
		t.Parallel()
		if _, err := samlauth.ParseXML([]byte(nested(64))); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a plain document passes", func(t *testing.T) {
		t.Parallel()
		doc, err := samlauth.ParseXML([]byte(
			`<?xml version="1.0" encoding="UTF-8"?><s:a xmlns:s="u"><!--c--><b x="1"/></s:a>`,
		))
		if err != nil || doc.Root().Tag != "a" {
			t.Fatalf("ParseXML = %v, %v", doc, err)
		}
	})
}
