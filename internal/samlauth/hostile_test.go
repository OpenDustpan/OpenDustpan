package samlauth_test

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"errors"
	"fmt"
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
	// The encoding of oneOver has the longest length that the decoder reads,
	// so only the check of the decoded length refuses it.
	oneOver := "<a>" + strings.Repeat("x", samlauth.MaxResponseBytes+1-len("<a></a>")) + "</a>"
	// Each row names the reason of the check that must refuse the value, so
	// that a row fails when its check is removed and a later check refuses
	// the value instead.
	tests := []struct{ name, value, reason string }{
		{"empty", "", "the value is empty"},
		{"not base64", "%%%not base64%%%", "not standard base64"},
		{"url alphabet", strings.ReplaceAll(b64("<a>>>???</a>"), "+", "-"), "not standard base64"},
		{"unused bits set", "PGEvPh==", "not standard base64"},
		{"line break", b64("<a/>")[:4] + "\n" + b64("<a/>")[4:], "line break"},
		{"carriage return", b64("<a/>")[:4] + "\r" + b64("<a/>")[4:], "line break"},
		{"more than the limit", b64(huge), "the value is longer"},
		{"one byte more than the limit", b64(oneOver), "the response is longer"},
		{"encoded text far over the limit", strings.Repeat("QUFB", samlauth.MaxResponseBytes), "the value is longer"},
		{"deflate data", base64.StdEncoding.EncodeToString(deflated.Bytes()), "not XML text"},
		{"plain text", b64("hello"), "not XML text"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := samlauth.DecodeResponse(tt.value)
			if !errors.Is(err, samlauth.ErrInvalidResponse) || !strings.Contains(err.Error(), tt.reason) {
				t.Fatalf("DecodeResponse error = %v (%d bytes), want ErrInvalidResponse with %q",
					err, len(got), tt.reason)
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
		{"end tag of another element", `<a></b>`},
		{"end tag before the root", `</x><a><b/></a><c>`},
		{"duplicate attribute", `<a ID="1" ID="2"/>`},
		{"duplicate attribute through two prefixes", `<a xmlns:p="u" xmlns:q="u" p:ID="1" q:ID="2"/>`},
		{"duplicate namespace declaration", `<a xmlns:p="u" xmlns:p="v"/>`},
		{"undeclared element prefix", `<p:a/>`},
		{"undeclared attribute prefix", `<a p:x="1"/>`},
		{"empty prefix declaration", `<a xmlns:p=""/>`},
		{"declaration of xmlns", `<a xmlns:xmlns="u"/>`},
		{"declaration of xml", `<a xmlns:xml="u"/>`},
		{"65 attributes", "<a" + attrs(65) + "/>"},
		{"long attribute value", `<a x="` + strings.Repeat("v", samlauth.MaxXMLValueBytes+1) + `"/>`},
		{"long text", "<a>" + strings.Repeat("v", samlauth.MaxXMLValueBytes+1) + "</a>"},
		{"long comment", "<a><!--" + strings.Repeat("v", samlauth.MaxXMLValueBytes+1) + "--></a>"},
		{"document over the limit", "<a>" + strings.Repeat("<!--"+strings.Repeat("v", 60<<10)+"-->", 5) + "</a>"},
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
	t.Run("the limits pass", func(t *testing.T) {
		t.Parallel()
		doc := `<a xmlns:p="u" xmlns:q="v" p:ID="1" q:ID="2" xml:lang="en"` + attrs(samlauth.MaxXMLAttributes-6) +
			` y="` + strings.Repeat("v", samlauth.MaxXMLValueBytes) + `">` +
			strings.Repeat("t", samlauth.MaxXMLValueBytes) + `<p:b xmlns:p="w" p:ID="3"/></a>`
		if _, err := samlauth.ParseXML([]byte(doc)); err != nil {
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

func attrs(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, ` x%d="1"`, i)
	}
	return b.String()
}

// TestGuardRefusalsAlone sends hostile input to the token guard without the
// etree layer behind it.
func TestGuardRefusalsAlone(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, doc string }{
		{"end tag of another element", `<a></b>`},
		{"end tag before the root", `</x><a><b/></a><c>`},
		{"duplicate attribute", `<a ID="1" ID="2"/>`},
		{"duplicate attribute through two prefixes", `<a xmlns:p="u" xmlns:q="u" p:ID="1" q:ID="2"/>`},
		{"undeclared element prefix", `<p:a/>`},
		{"other character set", `<?xml version="1.0" encoding="ISO-8859-1"?><a/>`},
		{"depth 65", strings.Repeat("<a>", 65) + strings.Repeat("</a>", 65)},
		{"end tag with no start tag", `</x><a/>`},
		{"no root", `<!--c-->`},
		{"unclosed root", `<a>`},
		{"attribute with two colons", `<a xmlns:x="u" x:y:z="1"/>`},
		{"attribute with a trailing colon", `<a x:="1"/>`},
		{"element with two colons", `<a:b:c xmlns:a="u"/>`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := samlauth.GuardStage([]byte(tt.doc)); !errors.Is(err, samlauth.ErrInvalidResponse) {
				t.Fatalf("GuardStage error = %v, want ErrInvalidResponse", err)
			}
		})
	}
}

// TestTreeRefusalsAlone sends hostile input to the etree layer without the
// token guard in front of it.
func TestTreeRefusalsAlone(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, doc string }{
		{"duplicate attribute", `<a ID="1" ID="2"/>`},
		{"duplicate attribute in a child", `<a><b ID="1" ID="2"/></a>`},
		{"other character set", `<?xml version="1.0" encoding="ISO-8859-1"?><a/>`},
		{"depth 65", strings.Repeat("<a>", 65) + strings.Repeat("</a>", 65)},
		{"end tag of another element", `<a></b>`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc, err := samlauth.TreeStage([]byte(tt.doc))
			if !errors.Is(err, samlauth.ErrInvalidResponse) {
				t.Fatalf("TreeStage error = %v (doc %v), want ErrInvalidResponse", err, doc != nil)
			}
		})
	}
}

// TestRefusalTextHasNoInput checks that the text of a refusal holds no part
// of the hostile input, so that a log line cannot carry it.
func TestRefusalTextHasNoInput(t *testing.T) {
	t.Parallel()
	const marker = "MARKER\r\ninjected"
	for _, doc := range []string{
		`<a ` + marker + `="1" ` + marker + `="2"/>`,
		`<` + marker + `:a/>`,
		`<a>` + marker + `</b>`,
		`<!DOCTYPE ` + marker + `><a/>`,
		`<a/>` + marker,
	} {
		_, err := samlauth.ParseXML([]byte(doc))
		if err == nil || strings.Contains(err.Error(), "MARKER") || strings.ContainsAny(err.Error(), "\r\n") {
			t.Fatalf("ParseXML error = %q, want a refusal without input text", err)
		}
	}
	if _, err := samlauth.DecodeResponse("MARKER%%%"); err == nil || strings.Contains(err.Error(), "MARKER") {
		t.Fatalf("DecodeResponse error = %q, want a refusal without input text", err)
	}
}
