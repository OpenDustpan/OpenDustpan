package runnerapi

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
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
// member set. The error wraps errBadBody. The answer to the client holds only the
// text of errBadBody, never the text of the body.
func decodeBody(body []byte, v any) (int, error) {
	// This read comes first, so that a body with too many unknown members costs little.
	//
	// Defense in depth: this decoder refuses a repeated name and invalid UTF-8 too. It
	// does not rely on the decode below.
	n, err := ignoredMembers(jsontext.NewDecoder(bytes.NewReader(body)), reflect.TypeOf(v))
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errBadBody, err)
	}

	if err := jsonv2.Unmarshal(body, v, jsonv2.RejectUnknownMembers(false)); err != nil {
		return 0, fmt.Errorf("%w: %w", errBadBody, err)
	}

	return n, nil
}

// maxIgnoredMembers bounds the unknown members of one body. A later release adds a
// few. Some paths read the body before they check a token, so a body of unknown
// members must not cost much.
const maxIgnoredMembers = 256

// boundIgnored returns an error for more than maxIgnoredMembers unknown members.
func boundIgnored(n int) error {
	if n > maxIgnoredMembers {
		return fmt.Errorf("%w: a body has at most %d unknown members", errBadBody, maxIgnoredMembers)
	}

	return nil
}

// ignoredMembers reads the next value of dec, which the caller decodes into a value
// of the type t, and returns the number of object members that t does not have. It
// returns an error for a member that differs from a member of t only in letter case.
// The error does not hold the name: the name is text of the client.
func ignoredMembers(dec *jsontext.Decoder, t reflect.Type) (int, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	kind := dec.PeekKind()

	switch {
	case kind == jsontext.KindBeginObject && t.Kind() == reflect.Struct:
		return ignoredInObject(dec, memberTypes(t))
	case kind == jsontext.KindBeginArray && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array):
		return ignoredInArray(dec, t.Elem())
	default:
		return 0, skipValue(dec)
	}
}

// ignoredInObject counts the members of the next object of dec that members does not
// have, also in the values of the members that it has.
func ignoredInObject(dec *jsontext.Decoder, members map[string]reflect.Type) (int, error) {
	if _, err := dec.ReadToken(); err != nil {
		return 0, fmt.Errorf("read an object: %w", err)
	}

	count := 0

	for dec.PeekKind() != jsontext.KindEndObject {
		tok, err := dec.ReadToken()
		if err != nil {
			return 0, fmt.Errorf("read a member name: %w", err)
		}

		// The next read of dec makes tok invalid, so name is a copy.
		name := tok.String()

		n, err := ignoredInMember(dec, members, name)
		if err != nil {
			return 0, err
		}

		count += n
		if err := boundIgnored(count); err != nil {
			return 0, err
		}
	}

	if _, err := dec.ReadToken(); err != nil {
		return 0, fmt.Errorf("read the end of an object: %w", err)
	}

	return count, nil
}

// ignoredInMember reads the value of the member name of an object whose known members
// are members. It returns 1 for a member that is not known, and the ignored members in
// the value of a known one.
func ignoredInMember(dec *jsontext.Decoder, members map[string]reflect.Type, name string) (int, error) {
	if member, ok := members[name]; ok {
		return ignoredMembers(dec, member)
	}

	for known := range members {
		if strings.EqualFold(known, name) {
			return 0, fmt.Errorf("%w: a member name has another letter case than %q", errBadBody, known)
		}
	}

	return 1, skipValue(dec)
}

// ignoredInArray counts the ignored members in the elements of the next array of dec,
// each of the type elem.
func ignoredInArray(dec *jsontext.Decoder, elem reflect.Type) (int, error) {
	if _, err := dec.ReadToken(); err != nil {
		return 0, fmt.Errorf("read an array: %w", err)
	}

	count := 0

	for dec.PeekKind() != jsontext.KindEndArray {
		n, err := ignoredMembers(dec, elem)
		if err != nil {
			return 0, err
		}

		count += n
		if err := boundIgnored(count); err != nil {
			return 0, err
		}
	}

	if _, err := dec.ReadToken(); err != nil {
		return 0, fmt.Errorf("read the end of an array: %w", err)
	}

	return count, nil
}

// skipValue reads the next value of dec and drops it.
func skipValue(dec *jsontext.Decoder) error {
	if err := dec.SkipValue(); err != nil {
		return fmt.Errorf("read a value: %w", err)
	}

	return nil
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
