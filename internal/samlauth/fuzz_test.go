package samlauth_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"testing"

	"github.com/beevik/etree"

	"opendustpan.org/opendustpan/internal/samlauth"
)

// fuzzSeeds returns the seed documents of the two fuzz targets.
func fuzzSeeds() []string {
	return []string{
		`<a/>`,
		`<?xml version="1.0" encoding="UTF-8"?><s:a xmlns:s="u"><!--c--><b x="1">t</b></s:a>`,
		`<!DOCTYPE a [<!ENTITY x SYSTEM "file:///etc/passwd">]><a>&x;</a>`,
		`<a ID="1" ID="2"/>`,
		`<a xmlns:p="u" xmlns:q="u" p:ID="1" q:ID="2"/>`,
		`</x><a><b/></a><c>`,
		`<a:b:c xmlns:a="u"/>`,
		`<a><![CDATA[x]]>&amp;&#x41;</a>`,
	}
}

func FuzzDecodeResponse(f *testing.F) {
	for _, s := range fuzzSeeds() {
		f.Add(base64.StdEncoding.EncodeToString([]byte(s)))
	}
	f.Add("PGEvPg==\n")
	f.Add("PGEvPg")
	f.Fuzz(func(t *testing.T, value string) {
		out, err := samlauth.DecodeResponse(value)
		if err != nil {
			if !errors.Is(err, samlauth.ErrInvalidResponse) {
				t.Fatalf("DecodeResponse error = %v, want ErrInvalidResponse", err)
			}
			return
		}
		if len(out) > samlauth.MaxResponseBytes {
			t.Fatalf("DecodeResponse accepted %d bytes", len(out))
		}
		// An accepted value is the one canonical encoding of its bytes.
		if base64.StdEncoding.EncodeToString(out) != value {
			t.Fatal("DecodeResponse accepted a value that is not the canonical encoding")
		}
	})
}

func FuzzParseXML(f *testing.F) {
	for _, s := range fuzzSeeds() {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		doc, err := samlauth.ParseXML(data)
		if err != nil {
			if !errors.Is(err, samlauth.ErrInvalidResponse) {
				t.Fatalf("ParseXML error = %v, want ErrInvalidResponse", err)
			}
			return
		}
		if bytes.Contains(data, []byte("<!")) && bytes.Contains(bytes.ToUpper(data), []byte("<!DOCTYPE")) {
			t.Fatal("ParseXML accepted a DOCTYPE")
		}
		checkRoundTrip(t, doc)
	})
}

// canonicalBytes writes doc with an end tag for each element and with escaped
// CR, tab and line feed characters, so that an empty text and
// the end-of-line rule of a later read do not change the tree.
func canonicalBytes(doc *etree.Document) ([]byte, error) {
	doc.WriteSettings.CanonicalText = true
	doc.WriteSettings.CanonicalAttrVal = true
	doc.WriteSettings.CanonicalEndTags = true
	b, err := doc.WriteToBytes()
	if err != nil {
		return nil, fmt.Errorf("write the tree: %w", err)
	}
	return b, nil
}

// checkRoundTrip fails t when a write and a new parse of doc change the tree.
func checkRoundTrip(t *testing.T, doc *etree.Document) {
	t.Helper()
	first, err := canonicalBytes(doc)
	if err != nil {
		t.Fatalf("WriteToBytes: %v", err)
	}
	again, err := samlauth.ParseXML(first)
	if err != nil {
		t.Fatalf("ParseXML of its own output: %v", err)
	}
	second, err := canonicalBytes(again)
	if err != nil {
		t.Fatalf("WriteToBytes: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("parse then write then parse changed the tree:\n%q\n%q", first, second)
	}
}
