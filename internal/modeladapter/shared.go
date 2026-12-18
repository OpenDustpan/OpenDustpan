package modeladapter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/internal/agent"
)

// Names of the JSON members that both formats write.
const (
	KeyType    = "type"
	KeyText    = "text"
	KeyRole    = "role"
	KeyContent = "content"
	// KeyStream is the member that asks for a stream.
	KeyStream = "stream"
)

// ToolParameters returns the JSON Schema of the parameters of a tool. The
// encoding of a map writes the keys in sorted order, so the bytes stay the
// same between requests, as a cache needs.
func ToolParameters(spec agent.ToolSpec) map[string]any {
	props := make(map[string]any, len(spec.Params))
	required := make([]string, 0, len(spec.Params))

	for _, p := range spec.Params {
		props[p.Name] = paramSchema(p)

		if p.Required {
			required = append(required, p.Name)
		}
	}

	schema := map[string]any{KeyType: "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}

	return schema
}

func paramSchema(p agent.Param) map[string]any {
	prop := map[string]any{KeyType: string(p.Type)}

	if p.Description != "" {
		prop["description"] = p.Description
	}

	if len(p.Enum) > 0 {
		prop["enum"] = p.Enum
	}

	if p.Type == agent.ParamArray {
		prop["items"] = map[string]any{KeyType: "object"}
	}

	if p.Max <= 0 {
		return prop
	}

	limits := map[agent.ParamType]string{
		agent.ParamString: "maxLength", agent.ParamInteger: "maximum", agent.ParamArray: "maxItems",
	}
	if key, ok := limits[p.Type]; ok {
		prop[key] = p.Max
	}

	return prop
}

// CacheControl returns the cache_control block of the cache mode
// breakpoints.
func CacheControl(s agent.ModelSettings) map[string]any {
	block := map[string]any{KeyType: "ephemeral"}
	if s.CacheTTL != "" {
		block["ttl"] = s.CacheTTL
	}

	return block
}

// OutputLimit returns the output token limit of a call: the lower of the
// limit of the request and the limit of the document, when the document has
// one.
func OutputLimit(req agent.ModelRequest, s agent.ModelSettings) int64 {
	limit := req.MaxOutputTokens
	if s.OutputMax > 0 && s.OutputMax < limit {
		limit = s.OutputMax
	}

	return limit
}

// Validate returns ErrInvalid for a request with no message or no output
// token limit, before any call.
func Validate(req agent.ModelRequest) error {
	if len(req.Messages) == 0 || req.MaxOutputTokens <= 0 {
		return agent.ErrInvalid
	}

	return nil
}

// JoinText joins the text parts of a message with a newline.
func JoinText(parts []agent.Part) string {
	var texts []string

	for i := range parts {
		if parts[i].Kind == agent.PartText {
			texts = append(texts, parts[i].Text)
		}
	}

	return strings.Join(texts, "\n")
}

// Canonical returns raw as compact JSON with sorted keys, or nil when raw is
// not JSON.
func Canonical(raw []byte) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return nil
	}

	out, err := json.Marshal(v)
	if err != nil {
		return nil
	}

	return out
}

// Marshal encodes v without HTML escaping, so a < or > in a prompt keeps its
// bytes.
func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}

	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Lookup returns the raw JSON value at the dotted path of obj, or false.
func Lookup(obj map[string]json.RawMessage, path string) (json.RawMessage, bool) {
	first, rest, more := strings.Cut(path, ".")

	v, ok := obj[first]
	if !ok {
		return nil, false
	}

	if !more {
		return v, !bytes.Equal(bytes.TrimSpace(v), []byte("null"))
	}

	var child map[string]json.RawMessage
	if json.Unmarshal(v, &child) != nil {
		return nil, false
	}

	return Lookup(child, rest)
}

// MergeDelta merges one delta of a stream into the value that was built.
// A string appends to a string, through a text buffer: call Freeze on the
// built value before it is encoded. An object merges key by key with the same
// rule. An array appends each element, and an element with an index field
// merges into the element with the same index. Another value replaces the
// built value.
func MergeDelta(built, delta any) any {
	switch d := delta.(type) {
	case string:
		if out, ok := AppendText(built, d); ok {
			return out
		}
	case map[string]any:
		if b, ok := built.(map[string]any); ok {
			for k, v := range d {
				b[k] = MergeDelta(b[k], v)
			}

			return b
		}
	case []any:
		if b, ok := built.([]any); ok {
			return mergeArray(b, d)
		}
	default:
	}

	return delta
}

func mergeArray(built, delta []any) []any {
	for _, e := range delta {
		obj, isObj := e.(map[string]any)
		idx, hasIdx := obj["index"]

		if isObj && hasIdx {
			if at := indexOf(built, idx); at >= 0 {
				built[at] = MergeDelta(built[at], e)

				continue
			}
		}

		built = append(built, e)
	}

	return built
}

func indexOf(list []any, idx any) int {
	for i, e := range list {
		if obj, ok := e.(map[string]any); ok && obj["index"] == idx {
			return i
		}
	}

	return -1
}

// Object is a JSON object with raw members. The adapters read the members of
// an answer by name from it. The names are the names of the wire format.
type Object map[string]json.RawMessage

// ParseObject decodes raw as an object. It returns nil for any other value.
func ParseObject(raw []byte) Object {
	var o Object
	if json.Unmarshal(raw, &o) != nil {
		return nil
	}

	return o
}

// Object returns the member name as an object, or nil.
func (o Object) Object(name string) Object { return ParseObject(o[name]) }

// String returns the member name as a string, or "" for another type.
func (o Object) String(name string) string {
	var s string
	if json.Unmarshal(o[name], &s) != nil {
		return ""
	}

	return s
}

// Int returns the member name as a whole number, or 0 for another type.
func (o Object) Int(name string) int64 {
	var n int64
	if json.Unmarshal(o[name], &n) != nil {
		return 0
	}

	return n
}

// Has reports whether the member name is present and not null.
func (o Object) Has(name string) bool {
	raw := bytes.TrimSpace(o[name])

	return len(raw) > 0 && !bytes.Equal(raw, []byte("null"))
}

// List returns the member name as a list of raw values, or nil.
func (o Object) List(name string) []json.RawMessage {
	var l []json.RawMessage
	if json.Unmarshal(o[name], &l) != nil {
		return nil
	}

	return l
}

// DecodeNumbers decodes raw into a value with json.Number for each number,
// so a delta keeps the text of an index.
func DecodeNumbers(raw []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var m map[string]any
	if dec.Decode(&m) != nil {
		return nil, false
	}

	return m, true
}

// textBuffer holds a string that a stream builds. Each append costs the
// length of the delta, so a stream of many small deltas costs time linear
// in the size of the answer and not quadratic.
type textBuffer struct {
	b strings.Builder
}

// AppendText appends d to built when built is a string or a text buffer,
// and returns the text buffer. It returns false for another value.
func AppendText(built any, d string) (any, bool) {
	switch b := built.(type) {
	case *textBuffer:
		if b == nil {
			return nil, false
		}

		b.b.WriteString(d)

		return b, true
	case string:
		tb := new(textBuffer)
		tb.b.Grow(len(b) + len(d))
		tb.b.WriteString(b)
		tb.b.WriteString(d)

		return tb, true
	default:
		return nil, false
	}
}

// Freeze returns v with each text buffer replaced by its string, in each
// object and each list. Call it before the value is encoded.
func Freeze(v any) any {
	switch t := v.(type) {
	case *textBuffer:
		if t == nil {
			return ""
		}

		return t.b.String()
	case map[string]any:
		for k, e := range t {
			t[k] = Freeze(e)
		}

		return t
	case []any:
		for i, e := range t {
			t[i] = Freeze(e)
		}

		return t
	default:
		return v
	}
}
