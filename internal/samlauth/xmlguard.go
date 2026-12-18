package samlauth

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/beevik/etree"
)

// Limits of the guarded XML reader.
const (
	// MaxXMLDepth is the deepest element nesting that the reader accepts.
	MaxXMLDepth = 64
	// MaxXMLTokens is the largest number of XML tokens that the reader accepts.
	MaxXMLTokens = 20000
	// MaxXMLAttributes is the largest number of attributes, namespace
	// declarations included, that the reader accepts on one element.
	MaxXMLAttributes = 64
	// MaxXMLValueBytes is the longest attribute value, text or comment, in
	// bytes, that the reader accepts.
	MaxXMLValueBytes = 64 << 10
)

// The two reserved prefixes. No declaration can bind either of them.
const (
	xmlPrefix   = "xml"
	xmlnsPrefix = "xmlns"
)

// ParseXML reads data as one XML document and returns its tree. The guard
// reads every token before etree sees the bytes, and it refuses:
//   - a DOCTYPE, an ENTITY, or any other directive;
//   - a processing instruction that is not the XML declaration at the start;
//   - an element nesting deeper than MaxXMLDepth;
//   - more than MaxXMLTokens tokens;
//   - more than MaxXMLAttributes attributes on one element;
//   - a value, a text or a comment longer than MaxXMLValueBytes bytes;
//   - an end tag that does not close the open element;
//   - an element or attribute name that does not survive a round trip, which
//     is a name with more than one colon or with an empty part;
//   - a prefix that no namespace declaration binds, and a declaration that
//     the namespaces recommendation forbids;
//   - two attributes of one element with the same name, also when two
//     prefixes bind the same namespace;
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
	return readTree(data)
}

// readTree reads data into an etree document with strict settings. ParseXML
// calls it only after the guard accepts data.
func readTree(data []byte) (*etree.Document, error) {
	doc := etree.NewDocument()
	doc.ReadSettings.Permissive = false
	// Defense in depth: the guard refuses each of these inputs too. These
	// settings stay so that etree refuses them if the guard has a gap: a
	// character set other than UTF-8, a deeper nesting, and a duplicate
	// attribute, which etree otherwise drops without an error.
	doc.ReadSettings.CharsetReader = refuseCharset
	doc.ReadSettings.MaxDepth = MaxXMLDepth
	doc.ReadSettings.PreserveDuplicateAttrs = true
	if _, err := doc.ReadFrom(bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("%w: the document is not well formed", ErrInvalidResponse)
	}
	if doc.Root() == nil {
		return nil, fmt.Errorf("%w: the document has no root element", ErrInvalidResponse)
	}
	if err := checkTreeAttrs(doc.Root()); err != nil {
		return nil, err
	}
	return doc, nil
}

func refuseCharset(string, io.Reader) (io.Reader, error) {
	return nil, refuse("the document is not UTF-8")
}

// checkTreeAttrs refuses an element of the tree that has two attributes with
// the same prefix and name.
//
// Defense in depth: the guard refuses a duplicate attribute before etree
// reads the bytes. This check stays so that a tree with a duplicate never
// leaves the reader if the guard has a gap.
func checkTreeAttrs(root *etree.Element) error {
	type key struct{ space, name string }
	open := []*etree.Element{root}
	for len(open) > 0 {
		e := open[len(open)-1]
		open = open[:len(open)-1]
		seen := make(map[key]struct{}, len(e.Attr))
		for _, a := range e.Attr {
			k := key{a.Space, a.Key}
			if _, dup := seen[k]; dup {
				return refuse("an element has a duplicate attribute")
			}
			seen[k] = struct{}{}
		}
		open = append(open, e.ChildElements()...)
	}
	return nil
}

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidResponse, fmt.Sprintf(format, args...))
}

// frame is one open element: its name as written and the namespace
// declarations on it.
type frame struct {
	name xml.Name
	ns   map[string]string
}

// guardState counts what the guard has read so far.
type guardState struct {
	tokens, roots int
	open          []frame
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
	if st.roots != 1 || len(st.open) != 0 {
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
		if st.tokens != 1 || t.Target != xmlPrefix {
			return refuse("the document has a processing instruction")
		}
	case xml.StartElement:
		return st.start(t, rawName(data, start))
	case xml.EndElement:
		return st.end(t)
	case xml.CharData:
		return st.text(t)
	case xml.Comment:
		// The structure checks read none of the text of a comment.
		if len(t) > MaxXMLValueBytes {
			return refuse("a comment is longer than %d bytes", MaxXMLValueBytes)
		}
	default:
		return refuse("the document has an unknown token")
	}
	return nil
}

// text refuses a long text and a text outside the root element.
func (st *guardState) text(t xml.CharData) error {
	if len(t) > MaxXMLValueBytes {
		return refuse("a text is longer than %d bytes", MaxXMLValueBytes)
	}
	if len(st.open) == 0 && len(bytes.TrimSpace(t)) > 0 {
		return refuse("the document has text outside the root element")
	}
	return nil
}

// end refuses an end tag that does not close the open element. The decoder
// reads raw tokens, and a raw token does not have this check.
func (st *guardState) end(t xml.EndElement) error {
	if len(st.open) == 0 {
		return refuse("an end tag has no start tag")
	}
	if st.open[len(st.open)-1].name != t.Name {
		return refuse("an end tag does not match its start tag")
	}
	st.open = st.open[:len(st.open)-1]
	return nil
}

func (st *guardState) start(t xml.StartElement, raw string) error {
	if len(st.open)+1 > MaxXMLDepth {
		return refuse("the document is deeper than %d elements", MaxXMLDepth)
	}
	if len(st.open) == 0 {
		st.roots++
		if st.roots > 1 {
			return refuse("the document has more than one root element")
		}
	}
	if err := checkName(t.Name, raw); err != nil {
		return err
	}
	ns, err := declarations(t.Attr)
	if err != nil {
		return err
	}
	st.open = append(st.open, frame{name: t.Name, ns: ns})
	if t.Name.Space != "" {
		if _, ok := st.resolve(t.Name.Space); !ok {
			return refuse("an element name has an undeclared prefix")
		}
	}
	return st.checkDuplicates(t.Attr)
}

// declarations checks the attributes of one element and returns the prefixes
// that the element declares, with their namespaces.
func declarations(attrs []xml.Attr) (map[string]string, error) {
	if len(attrs) > MaxXMLAttributes {
		return nil, refuse("an element has more than %d attributes", MaxXMLAttributes)
	}
	var ns map[string]string
	for _, a := range attrs {
		if err := checkAttrName(a.Name); err != nil {
			return nil, err
		}
		if len(a.Value) > MaxXMLValueBytes {
			return nil, refuse("an attribute value is longer than %d bytes", MaxXMLValueBytes)
		}
		if a.Name.Space != xmlnsPrefix {
			continue
		}
		if err := checkDeclaration(a.Name.Local, a.Value); err != nil {
			return nil, err
		}
		if ns == nil {
			ns = make(map[string]string)
		}
		ns[a.Name.Local] = a.Value
	}
	return ns, nil
}

// checkDeclaration refuses a namespace declaration with an empty namespace,
// which the namespaces recommendation forbids for a prefix, and a declaration
// of a reserved prefix. The recommendation allows a declaration of "xml" to
// its fixed namespace, but the reader refuses it too, so that the prefix
// "xml" always has its fixed namespace.
func checkDeclaration(prefix, value string) error {
	if value == "" {
		return refuse("a namespace declaration has no namespace")
	}
	if prefix == xmlnsPrefix || prefix == xmlPrefix {
		return refuse("a namespace declaration binds a reserved prefix")
	}
	return nil
}

// resolve returns the namespace that prefix has in the open element. No
// declaration can bind the prefix "xml", so the result for it is the prefix
// itself, which names its fixed namespace.
func (st *guardState) resolve(prefix string) (string, bool) {
	if prefix == xmlPrefix {
		return xmlPrefix, true
	}
	for _, f := range slices.Backward(st.open) {
		if ns, ok := f.ns[prefix]; ok {
			return ns, true
		}
	}
	return "", false
}

// checkDuplicates refuses two attributes with the same name. It compares the
// namespaces of the prefixes, not the prefixes, so that two prefixes for one
// namespace do not make two names.
func (st *guardState) checkDuplicates(attrs []xml.Attr) error {
	type key struct {
		declaration bool
		space, name string
	}
	seen := make(map[key]struct{}, len(attrs))
	for _, a := range attrs {
		k := key{declaration: a.Name.Space == xmlnsPrefix, space: "", name: a.Name.Local}
		if a.Name.Space != "" && !k.declaration {
			ns, ok := st.resolve(a.Name.Space)
			if !ok {
				return refuse("an attribute name has an undeclared prefix")
			}
			k.space = ns
		}
		if _, dup := seen[k]; dup {
			return refuse("an element has a duplicate attribute")
		}
		seen[k] = struct{}{}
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
