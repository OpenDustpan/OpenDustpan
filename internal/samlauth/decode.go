// Package samlauth signs a user in with SAML 2.0. This part reads the
// response of the identity provider: it decodes the form value and parses the
// XML with a guarded reader. Each check here stands alone. No check relies on
// the XML library or on a later step to refuse a hostile input.
package samlauth

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// MaxResponseBytes is the largest SAML response, in bytes, that the adapter
// accepts. It applies to the decoded XML, and the encoded form value is
// limited to the size that this decoded size needs.
const MaxResponseBytes = 256 << 10

// ErrInvalidResponse is the cause of every refusal of a SAML response by the
// decoder or by the XML reader. The text of a wrapped error names the check
// that refused the input, and never holds the input.
var ErrInvalidResponse = errors.New("invalid SAML response")

// maxEncodedBytes is the longest base64 text that can decode to
// MaxResponseBytes bytes.
const base64Group = 3

const maxEncodedBytes = (MaxResponseBytes + base64Group - 1) / base64Group * 4

// DecodeResponse decodes the value of the SAMLResponse form field of the
// HTTP-POST binding. The value is standard base64 with padding and nothing
// else: no line break, no space and no URL alphabet. The result is the XML
// text. A value that decodes to more than MaxResponseBytes bytes, or to
// anything that does not start with "<" (compressed data, for example), is
// refused. The HTTP-POST binding has no compression, so the decoder never
// inflates a value.
func DecodeResponse(value string) ([]byte, error) {
	if value == "" {
		return nil, fmt.Errorf("%w: the value is empty", ErrInvalidResponse)
	}
	// Check the length before the decode, so that the decode never makes a
	// large buffer.
	if len(value) > maxEncodedBytes {
		return nil, fmt.Errorf("%w: the value is longer than %d bytes", ErrInvalidResponse, maxEncodedBytes)
	}
	// The base64 decoder of the standard library skips CR and LF, so the
	// adapter refuses them itself.
	if strings.ContainsAny(value, "\r\n") {
		return nil, fmt.Errorf("%w: the value has a line break", ErrInvalidResponse)
	}
	out, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("%w: the value is not standard base64", ErrInvalidResponse)
	}
	if len(out) > MaxResponseBytes {
		return nil, fmt.Errorf("%w: the response is longer than %d bytes", ErrInvalidResponse, MaxResponseBytes)
	}
	// Defense in depth: the XML reader refuses text that is not XML too.
	// This check stays so that a compressed value is refused before any
	// reader sees it, and so that a new caller cannot skip it.
	if !bytes.HasPrefix(bytes.TrimLeft(out, " \t\r\n"), []byte("<")) {
		return nil, fmt.Errorf("%w: the response is not XML text", ErrInvalidResponse)
	}
	return out, nil
}
