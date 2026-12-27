package runnerapi

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
)

// decodeBody decodes the JSON object in body into v, and returns the number of
// members that v does not have. A client of a later release can send a member that
// this server does not know, so the server ignores it.
//
// All else is strict. It refuses a member name that differs from its json tag only
// in letter case, a member that occurs two times (also when one name uses an
// escape, and also in a value that the server ignores), invalid UTF-8 and data
// after the object. So a second member can never change a value that the first
// member set. The error wraps errBadBody, and names the fault with no text of the
// body, see bodyFault. The answer to the client holds only the text of errBadBody.
func decodeBody(body []byte, v any) (int, error) {
	// This read comes first, so that a body with too much unknown content costs little.
	//
	// Defense in depth: this decoder refuses a repeated name and invalid UTF-8 too. It
	// does not rely on the decode below.
	r := memberReader{
		dec: jsontext.NewDecoder(bytes.NewReader(body)), types: map[reflect.Type]map[string]reflect.Type{},
		ignored: 0, ignoredBytes: 0,
	}
	if err := r.value(reflect.TypeOf(v)); err != nil {
		return 0, bodyFault(err)
	}

	if err := jsonv2.Unmarshal(body, v, jsonv2.RejectUnknownMembers(false)); err != nil {
		return 0, bodyFault(err)
	}

	return r.ignored, nil
}

// ruleError is the text of a rule of this package that a body breaks. It holds no
// text of the client.
type ruleError string

func (e ruleError) Error() string { return errBadBody.Error() + ": " + string(e) }

// Unwrap returns errBadBody.
func (ruleError) Unwrap() error { return errBadBody }

// bodyFault returns the error of a body that decodeBody could not read. It names the
// kind of the fault and its position, never a name or a value of the body: the
// decoder quotes them, and a body can hold a token. An error of no known kind gives
// errBadBody only.
func bodyFault(err error) error {
	if rule, ok := errors.AsType[ruleError](err); ok {
		return rule
	}

	if fault, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		return fmt.Errorf("%w: the JSON is not valid at byte %d", errBadBody, fault.ByteOffset)
	}

	if fault, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
		return fmt.Errorf("%w: a member has a wrong type at byte %d", errBadBody, fault.ByteOffset)
	}

	return errBadBody
}

// The bounds of the unknown content of one body. A later release adds a few small
// members. Some paths read the body before they check a token, so unknown content
// must not cost much.
const (
	// maxIgnoredMembers bounds the unknown members.
	maxIgnoredMembers = 256
	// maxIgnoredBytes bounds the size of the values of all unknown members.
	maxIgnoredBytes = 64 << 10
)

// memberReader reads a body and counts its unknown members.
type memberReader struct {
	dec *jsontext.Decoder
	// types holds the members of each type that the reader met. A list can have many
	// elements of one type, and memberTypes costs much more than the read of an element.
	types map[reflect.Type]map[string]reflect.Type
	// ignored is the number of unknown members, and ignoredBytes the size of their
	// values.
	ignored      int
	ignoredBytes int64
}

// value reads the next value, which the caller decodes into a value of the type t, and
// counts the object members that t does not have. It returns an error for a member that
// differs from a member of t only in letter case. The error does not hold the name: the
// name is text of the client.
func (r *memberReader) value(t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	kind := r.dec.PeekKind()

	switch {
	case kind == jsontext.KindBeginObject && t.Kind() == reflect.Struct:
		members, ok := r.types[t]
		if !ok {
			members = memberTypes(t)
			r.types[t] = members
		}

		return r.object(members)
	case kind == jsontext.KindBeginArray && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array):
		return r.array(t.Elem())
	}

	if err := r.dec.SkipValue(); err != nil {
		return fmt.Errorf("read a value: %w", err)
	}

	return nil
}

// object reads the next object, whose known members are members.
func (r *memberReader) object(members map[string]reflect.Type) error {
	if _, err := r.dec.ReadToken(); err != nil {
		return fmt.Errorf("read an object: %w", err)
	}

	for r.dec.PeekKind() != jsontext.KindEndObject {
		tok, err := r.dec.ReadToken()
		if err != nil {
			return fmt.Errorf("read a member name: %w", err)
		}

		// The next read of dec makes tok invalid, so the name is a copy.
		if err := r.member(members, tok.String()); err != nil {
			return err
		}
	}

	if _, err := r.dec.ReadToken(); err != nil {
		return fmt.Errorf("read the end of an object: %w", err)
	}

	return nil
}

// member reads the value of the member name of an object whose known members are
// members.
func (r *memberReader) member(members map[string]reflect.Type, name string) error {
	if t, ok := members[name]; ok {
		return r.value(t)
	}

	for known := range members {
		if strings.EqualFold(known, name) {
			return ruleError("a member name has another letter case than " + known)
		}
	}

	r.ignored++
	if r.ignored > maxIgnoredMembers {
		return ruleError(fmt.Sprintf("a body has at most %d unknown members", maxIgnoredMembers))
	}

	return r.skipUnknown()
}

// array reads the next array, each element of the type elem.
func (r *memberReader) array(elem reflect.Type) error {
	if _, err := r.dec.ReadToken(); err != nil {
		return fmt.Errorf("read an array: %w", err)
	}

	for r.dec.PeekKind() != jsontext.KindEndArray {
		if err := r.value(elem); err != nil {
			return err
		}
	}

	if _, err := r.dec.ReadToken(); err != nil {
		return fmt.Errorf("read the end of an array: %w", err)
	}

	return nil
}

// skipUnknown reads the value of an unknown member and drops it. It checks the size
// after each token, so it stops soon after the bound.
func (r *memberReader) skipUnknown() error {
	depth := r.dec.StackDepth()

	for {
		before := r.dec.InputOffset()

		if _, err := r.dec.ReadToken(); err != nil {
			return fmt.Errorf("read an unknown value: %w", err)
		}

		r.ignoredBytes += r.dec.InputOffset() - before
		if r.ignoredBytes > maxIgnoredBytes {
			return ruleError(fmt.Sprintf("the unknown members of a body hold at most %d bytes", maxIgnoredBytes))
		}

		if r.dec.StackDepth() == depth {
			return nil
		}
	}
}

// memberTypes returns the type of each JSON member of the struct type t, by its name.
func memberTypes(t reflect.Type) map[string]reflect.Type {
	members := make(map[string]reflect.Type, t.NumField())

	for _, f := range reflect.VisibleFields(t) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")

		switch {
		case !f.IsExported() || f.Anonymous && name == "" || name == "-":
		case name == "":
			members[f.Name] = f.Type
		default:
			members[name] = f.Type
		}
	}

	return members
}

// maxIgnoredClients bounds the clients that ignoredLog remembers.
const maxIgnoredClients = 4096

// ignoredLog writes one debug line for each client that sends members that the
// server does not know. The zero value is ready.
type ignoredLog struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

// first reports whether client has no line yet, and remembers it. A full memory
// starts again, so a client can then get a second line.
func (l *ignoredLog) first(client string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if _, ok := l.seen[client]; ok {
		return false
	}

	if l.seen == nil || len(l.seen) >= maxIgnoredClients {
		l.seen = make(map[string]struct{})
	}

	l.seen[client] = struct{}{}

	return true
}

// noteIgnored writes the debug line of a client whose request had n members that the
// server ignored. The line holds the number, and never a name or a value of a
// member. The attribute client names a runner, or the workspace of a claim, and a
// caller passes it only after the server verified the request.
func (h *Handler) noteIgnored(ctx context.Context, client slog.Attr, n int) {
	if n == 0 || !h.ignored.first(client.String()) {
		return
	}

	h.logger.DebugContext(ctx, "the server ignored fields of a runner protocol request that it does not know",
		client, slog.Int("fields", n))
}

// noteRunner is noteIgnored for the runner with the ID runnerID.
func (h *Handler) noteRunner(ctx context.Context, runnerID string, n int) {
	h.noteIgnored(ctx, slog.String("runner", runnerID), n)
}
