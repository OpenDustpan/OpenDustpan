package samlauth

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/beevik/etree"
)

// Limits of the guarded XML reader.
const (
	// MaxXMLDepth is the deepest element nesting that the reader accepts.
	MaxXMLDepth = 64
	// MaxXMLTokens is the largest number of XML tokens that the reader accepts.
	MaxXMLTokens = 20000
)

// ParseXML reads data as one XML document and returns its tree. The guard
// reads every token before etree sees the bytes, and it refuses:
//   - a DOCTYPE, an ENTITY, or any other directive;
//   - a processing instruction that is not the XML declaration at the start;
//   - an element nesting deeper than MaxXMLDepth;
//   - more than MaxXMLTokens tokens;
//   - an element or attribute name that does not survive a round trip, which
//     is a name with more than one colon or with an empty part;
//   - text outside the one root element, other than white space and comments;
//   - a character set other than UTF-8.
//
// Defense in depth: the XML signature library and the round-trip validator
// of the SAML library check the same classes of input later. This reader does
// not rely on either of them.
func ParseXML(data []byte) (*etree.Document, error) {
	if len(data) > MaxResponseBytes {
		return nil, fmt.Errorf("%w: the document is longer than %d bytes", ErrInvalidResponse, MaxResponseBytes)
	}
	if err := guard(data); err != nil {
		return nil, err
	}
	doc := etree.NewDocument()
	doc.ReadSettings.Permissive = false
	if _, err := doc.ReadFrom(bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("%w: the document is not well formed", ErrInvalidResponse)
	}
	if doc.Root() == nil {
		return nil, fmt.Errorf("%w: the document has no root element", ErrInvalidResponse)
	}
	return doc, nil
}

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidResponse, fmt.Sprintf(format, args...))
}

// guardState counts what the guard has read so far.
type guardState struct {
	depth, tokens, roots int
}

func guard(data []byte) error {
	dec := xml.NewDecoder(bytes.NewReader(data))
	// A nil CharsetReader makes the decoder refuse any encoding but UTF-8.
	dec.CharsetReader = nil
	var st guardState
	for {
		start := dec.InputOffset()
		tok, err := dec.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return refuse("the document is not well formed")
		}
		st.tokens++
		if st.tokens > MaxXMLTokens {
			return refuse("the document has more than %d tokens", MaxXMLTokens)
		}
		if err := st.token(tok, data, start); err != nil {
			return err
		}
	}
	if st.roots != 1 || st.depth != 0 {
		return refuse("the document has no single root element")
	}
	return nil
}

// token checks one token and updates the counts.
func (st *guardState) token(tok xml.Token, data []byte, start int64) error {
	switch t := tok.(type) {
	case xml.Directive:
		return refuse("the document has a directive")
	case xml.ProcInst:
		if st.tokens != 1 || t.Target != "xml" {
			return refuse("the document has a processing instruction")
		}
	case xml.StartElement:
		return st.start(t, rawName(data, start))
	case xml.EndElement:
		st.depth--
	case xml.CharData:
		if st.depth == 0 && len(bytes.TrimSpace(t)) > 0 {
			return refuse("the document has text outside the root element")
		}
	default:
		// A comment is allowed. The structure checks read none of its text.
	}
	return nil
}

func (st *guardState) start(t xml.StartElement, raw string) error {
	st.depth++
	if st.depth > MaxXMLDepth {
		return refuse("the document is deeper than %d elements", MaxXMLDepth)
	}
	if st.depth == 1 {
		st.roots++
		if st.roots > 1 {
			return refuse("the document has more than one root element")
		}
	}
	if err := checkName(t.Name, raw); err != nil {
		return err
	}
	for _, a := range t.Attr {
		if err := checkAttrName(a.Name); err != nil {
			return err
		}
	}
	return nil
}

// rawName returns the name text of the start tag that begins at or after
// offset in data, as it is written in the document.
func rawName(data []byte, offset int64) string {
	i := bytes.IndexByte(data[offset:], '<')
	if i < 0 {
		return ""
	}
	rest := data[int(offset)+i+1:]
	end := bytes.IndexAny(rest, " \t\r\n/>")
	if end < 0 {
		return string(rest)
	}
	return string(rest[:end])
}

// checkName compares the name that the decoder parsed with the name as it is
// written. A name with more than one colon, or with an empty part, is refused.
func checkName(n xml.Name, raw string) error {
	if strings.Count(raw, ":") > 1 || strings.HasPrefix(raw, ":") || strings.HasSuffix(raw, ":") {
		return refuse("an element name does not round-trip")
	}
	return checkAttrName(n)
}

func checkAttrName(n xml.Name) error {
	if strings.Contains(n.Local, ":") || strings.Contains(n.Space, ":") || n.Local == "" {
		return refuse("a name does not round-trip")
	}
	return nil
}
