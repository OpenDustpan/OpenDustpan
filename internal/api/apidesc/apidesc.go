// Package apidesc holds the types for the description of the tool-neutral
// REST API, the check that compares a description with a route table, and the
// writer of the OpenAPI document.
//
// The package reads no route table. A caller gives it the operations that the
// route tables reduce to.
package apidesc

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// Prefix is the path prefix of the tool-neutral REST API. The description
// covers a path under this prefix and the two prefixes that
// allowedOutsidePrefixes returns: /api/agent/ and /api/server/egress-allowlist.
// It covers no other path.
const Prefix = "/api/dustpan/v1/"

// allowedOutsidePrefixes returns the path prefixes outside Prefix that the
// description still holds: the model connection routes and the egress
// allowlist of the installation. Any other path outside Prefix stays outside
// the description.
func allowedOutsidePrefixes() []string {
	return []string{"/api/agent/", "/api/server/egress-allowlist"}
}

// isAllowedOutside reports whether path is under one of the allowed prefixes
// outside Prefix. A prefix that ends in a slash matches by prefix. Another
// entry matches itself and any path below it.
func isAllowedOutside(path string) bool {
	for _, prefix := range allowedOutsidePrefixes() {
		if strings.HasSuffix(prefix, "/") {
			if strings.HasPrefix(path, prefix) {
				return true
			}

			continue
		}

		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}

	return false
}

// ErrInvalidOperation means that an operation breaks the allowlists of
// Validate, or that a list holds the same key twice.
var ErrInvalidOperation = errors.New("apidesc: operation is not valid")

// Operation is one endpoint of the description: a method and a path pattern,
// with the actions that the route declares. A route table and a description
// both reduce to a list of operations, so Diff can compare them.
//
// The fields of Operation are the contract of the drift check: Diff compares
// each of them, except Bodies and Description. A body type only describes a
// body, and a description only informs a person. The writer holds both, and the
// golden file of the document checks them, so Diff does not change when a body
// gets a schema.
type Operation struct {
	// ID is the operationId of the description, in lowerCamelCase, for
	// example listUnits. A generator names an SDK method from it, so an ID
	// never changes with a path. It is unique in the description.
	ID string
	// Method is the HTTP method in capital letters, for example GET.
	Method string
	// Path is the path pattern with the wildcards of net/http, for example
	// /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}.
	Path string
	// Tags group the operation in the description and in an SDK. An
	// operation has one to three tags. The first tag names the group.
	Tags []string
	// Actions lists the actions that the route declares, for example
	// unit:read. A public route has none.
	Actions []string
	// ActionObjects gives the kind of the object of each action, for example
	// collection for unit:lock on a collection. It has one entry for each
	// action, and each kind is one of the constants Kind...
	ActionObjects map[string]string
	// Public is true for a route that needs no sign-in.
	Public bool
	// IdempotencyKey is true for a route that takes the Idempotency-Key
	// header.
	IdempotencyKey bool
	// IfMatch is true for a route that takes the If-Match header and works
	// without it.
	IfMatch bool
	// IfMatchRequired is true for a route that takes the If-Match header and
	// answers 428 without it. A route sets IfMatch or IfMatchRequired, never
	// both.
	IfMatchRequired bool
	// CreateOnly is true for a route that takes the If-None-Match header with
	// the value *: the request then makes the object and never replaces one.
	CreateOnly bool
	// ETag is true for a route whose answer holds the ETag header.
	ETag bool
	// Query lists the query parameters that the route reads. A handler gets
	// the value of a declared name only, through QueryOf.
	Query []QueryParam
	// Statuses are the status codes that the success answer can have, in
	// ascending order, for example [204], or [200, 201] for a route that
	// answers 201 for a first write and 200 for a replacement. A route has at
	// least one. The description gives one key for each code.
	Statuses []int
	// Bodies names the body of the request and the body of the success
	// answer. It is nil for a route that names none, and Build refuses that.
	Bodies *Bodies
	// Description is a text for a person, or is empty.
	Description string
}

// Validate returns ErrInvalidOperation, wrapped, when the operation breaks an
// allowlist: the ID, the method, the path, the tags or the actions. It refuses
// a value and does not change it to make it valid.
//
// Defense in depth: a handler and a route test check the same fields. This
// check stays so that a new caller of Diff or of the generator cannot skip it
// and read a hostile path as a match.
func (o Operation) Validate() error {
	if !operationID.MatchString(o.ID) {
		return fmt.Errorf(
			"%w: operation ID %q of %s %s is not lowerCamelCase",
			ErrInvalidOperation, o.ID, o.Method, o.Path,
		)
	}

	if err := validateTags(o); err != nil {
		return err
	}

	if err := validateStatus(o); err != nil {
		return err
	}

	if o.IfMatch && o.IfMatchRequired {
		return fmt.Errorf(
			"%w: %s %s sets If-Match as optional and as required", ErrInvalidOperation, o.Method, o.Path,
		)
	}

	if !allowedMethod(o.Method) {
		return fmt.Errorf("%w: method %q", ErrInvalidOperation, o.Method)
	}

	if err := validatePath(o.Path); err != nil {
		return err
	}

	if err := validateActions(o); err != nil {
		return err
	}

	if err := validateQuery(o); err != nil {
		return err
	}

	if err := validateDescription(o); err != nil {
		return err
	}

	return validateObjects(o)
}

// maxDescription is the longest description of an operation.
const maxDescription = 600

// validateDescription refuses a description that is too long or that holds a
// control character. A generator writes the text into a comment of the client.
func validateDescription(o Operation) error {
	if len(o.Description) > maxDescription ||
		strings.ContainsFunc(o.Description, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return fmt.Errorf("%w: the description of %s %s is not valid", ErrInvalidOperation, o.Method, o.Path)
	}

	return nil
}

// validateStatus refuses an empty set of success statuses, a status outside
// 200 to 299, a duplicate, a set that is not in ascending order, and a 204 for
// a route that names a body in its answer.
func validateStatus(o Operation) error {
	if len(o.Statuses) == 0 {
		return fmt.Errorf("%w: %s %s has no success status", ErrInvalidOperation, o.Method, o.Path)
	}

	for i, status := range o.Statuses {
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			return fmt.Errorf(
				"%w: success status %d of %s %s is not a 2xx status", ErrInvalidOperation, status, o.Method, o.Path,
			)
		}

		if i > 0 && status <= o.Statuses[i-1] {
			return fmt.Errorf(
				"%w: success status %d of %s %s is a duplicate or is out of order",
				ErrInvalidOperation, status, o.Method, o.Path,
			)
		}

		if status == http.StatusNoContent && o.bodies().Response.kind == bodyTyped {
			return fmt.Errorf(
				"%w: %s %s answers 204 and names a body for the answer", ErrInvalidOperation, o.Method, o.Path,
			)
		}
	}

	return nil
}

// validateObjects refuses an action without an object kind, an object kind
// for something that is not an action of the route, and a kind outside the
// allowlist.
func validateObjects(o Operation) error {
	for _, action := range o.Actions {
		kind, ok := o.ActionObjects[action]
		if !ok {
			return fmt.Errorf(
				"%w: action %q of %s %s names no object kind", ErrInvalidOperation, action, o.Method, o.Path,
			)
		}

		if !validObjectKind(kind) {
			return fmt.Errorf("%w: object kind %q of action %q is not allowed", ErrInvalidOperation, kind, action)
		}
	}

	if len(o.ActionObjects) != len(o.Actions) {
		return fmt.Errorf(
			"%w: %s %s names an object kind for an action it does not declare", ErrInvalidOperation, o.Method, o.Path,
		)
	}

	return nil
}

// allowedMethod reports whether the method is on the allowlist.
func allowedMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// maxTags is the largest number of tags of one operation.
const maxTags = 3

var (
	operationID    = regexp.MustCompile(`^[a-z][a-zA-Z0-9]{2,63}$`)
	tagGrammar     = regexp.MustCompile(`^[a-z]+(-[a-z]+)*$`)
	literalSegment = regexp.MustCompile(`^[a-z0-9-]+$`)
	// fileSegment is the one literal with a suffix: openapi.json. Only the
	// last segment of a path may be one, for the route that serves the
	// document.
	fileSegment   = regexp.MustCompile(`^openapi\.json$`)
	wildcardName  = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
	actionGrammar = regexp.MustCompile(`^[a-z]+:[a-z]+(-[a-z]+)*$`)
)

// validateTags refuses an operation with no tag, with more than maxTags, with
// a tag that breaks the grammar or with a tag twice.
func validateTags(o Operation) error {
	if len(o.Tags) == 0 || len(o.Tags) > maxTags {
		return fmt.Errorf(
			"%w: %s %s has %d tags, want 1 to %d",
			ErrInvalidOperation,
			o.Method,
			o.Path,
			len(o.Tags),
			maxTags,
		)
	}

	for i, tag := range o.Tags {
		if !tagGrammar.MatchString(tag) {
			return fmt.Errorf("%w: tag %q is not kebab-case words", ErrInvalidOperation, tag)
		}

		if slices.Contains(o.Tags[:i], tag) {
			return fmt.Errorf("%w: tag %q appears twice", ErrInvalidOperation, tag)
		}
	}

	return nil
}

// validatePath allows a path under Prefix whose segments are literals
// ([a-z0-9-]+) or wildcards. The last segment may also be openapi.json. A wildcard is {name} with name
// [a-z_][a-z0-9_]*.
// {name...} and {$} are allowed in the last segment only. A path under one of
// the allowed prefixes outside Prefix follows the same segment rules.
func validatePath(path string) error {
	var rest string

	switch {
	case strings.HasPrefix(path, Prefix):
		rest, _ = strings.CutPrefix(path, Prefix)
		if rest == "" {
			return fmt.Errorf("%w: path %q is outside %s", ErrInvalidOperation, path, Prefix)
		}
	case isAllowedOutside(path):
		rest = strings.TrimPrefix(path, "/")
	default:
		return fmt.Errorf("%w: path %q is outside %s", ErrInvalidOperation, path, Prefix)
	}

	segments := strings.Split(rest, "/")
	for i, seg := range segments {
		last := i == len(segments)-1
		if !validSegment(seg, last) && (!last || !fileSegment.MatchString(seg)) {
			return fmt.Errorf("%w: path %q holds the segment %q that is not allowed", ErrInvalidOperation, path, seg)
		}
	}

	return nil
}

// validSegment reports whether one path segment is a literal or a wildcard
// that is allowed at its place. An empty segment, a dot segment, an encoded
// dot, a query, a fragment, a space and CR or LF all fail the literal rule.
func validSegment(seg string, last bool) bool {
	if literalSegment.MatchString(seg) {
		return true
	}

	name, ok := strings.CutPrefix(seg, "{")
	if !ok {
		return false
	}

	name, ok = strings.CutSuffix(name, "}")
	if !ok {
		return false
	}

	if name == "$" {
		return last
	}

	if base, rest := strings.CutSuffix(name, "..."); rest {
		return last && wildcardName.MatchString(base)
	}

	return wildcardName.MatchString(name)
}

// validateActions refuses an empty action, a repeated action and an action
// that breaks the grammar <area>:<verb>. A public route has no actions. A
// route that is not public has at least one.
func validateActions(o Operation) error {
	if o.Public && len(o.Actions) > 0 {
		return fmt.Errorf("%w: actions of %s %s are set on a public route", ErrInvalidOperation, o.Method, o.Path)
	}

	if !o.Public && len(o.Actions) == 0 {
		return fmt.Errorf(
			"%w: actions of %s %s are missing on a route that is not public",
			ErrInvalidOperation,
			o.Method,
			o.Path,
		)
	}

	seen := make(map[string]bool, len(o.Actions))

	for _, action := range o.Actions {
		if !actionGrammar.MatchString(action) {
			return fmt.Errorf("%w: action %q is not <area>:<verb>", ErrInvalidOperation, action)
		}

		if seen[action] {
			return fmt.Errorf("%w: action %q appears twice", ErrInvalidOperation, action)
		}

		seen[action] = true
	}

	return nil
}

// Key names the operation for a comparison: the method and the path with the
// name of each wildcard removed, because two wildcards at the same place
// match the same requests whatever their names are.
func (o Operation) Key() string {
	segments := strings.Split(o.Path, "/")
	for i, s := range segments {
		segments[i] = wildcardKey(s)
	}

	return o.Method + " " + strings.Join(segments, "/")
}

// wildcardKey returns a path segment with the name of its wildcard removed.
// A segment that is not a wildcard stays as it is.
func wildcardKey(segment string) string {
	if !strings.HasPrefix(segment, "{") || !strings.HasSuffix(segment, "}") {
		return segment
	}

	switch {
	case segment == "{$}":
		return segment
	case strings.HasSuffix(segment, "...}"):
		return "{...}"
	default:
		return "{}"
	}
}

// Drift is the difference between a route table and a description.
type Drift struct {
	// Undescribed holds the keys of the routes that the description lacks.
	Undescribed []string
	// Unrouted holds the keys of the operations that no route serves.
	Unrouted []string
	// Mismatch holds the keys of the operations that exist in both lists but
	// differ in their ID, their path, their tags, their actions, the object
	// kinds of their actions, their public flag, their header flags or their
	// query parameters.
	Mismatch []string
	// patterns maps each key of the three lists to the exact pattern of the
	// route, or of the operation when no route has the key.
	patterns map[string]string
}

// Empty reports whether the route table and the description agree.
func (d Drift) Empty() bool {
	return len(d.Undescribed) == 0 && len(d.Unrouted) == 0 && len(d.Mismatch) == 0
}

// Problems returns one line for each key of the drift. Each line names the
// exact pattern, what differs and the one command that writes the
// description again.
func (d Drift) Problems() []string {
	out := make([]string, 0, len(d.Undescribed)+len(d.Unrouted)+len(d.Mismatch))

	for _, key := range d.Undescribed {
		out = append(out, fmt.Sprintf(
			"%s is served, and the description has no operation for it: give the route a label, then run %s",
			d.pattern(key), FixCommand,
		))
	}

	for _, key := range d.Unrouted {
		out = append(out, fmt.Sprintf(
			"%s is in the description, and no route serves it: run %s", d.pattern(key), FixCommand,
		))
	}

	for _, key := range d.Mismatch {
		out = append(out, fmt.Sprintf(
			"%s differs between the route and the description: run %s", d.pattern(key), FixCommand,
		))
	}

	return out
}

// pattern returns the exact pattern of a key, or the key when Diff did not
// record one.
func (d Drift) pattern(key string) string {
	if p, ok := d.patterns[key]; ok {
		return p
	}

	return key
}

// Diff compares the routes with the described operations. It fails closed:
// it returns an error, and no Drift, when either list holds an operation that
// Validate refuses or a key twice, so a malformed input never reads as a
// match. Each list in the result is sorted.
func Diff(routes, described []Operation) (Drift, error) {
	routeByKey, err := index(routes)
	if err != nil {
		return Drift{}, fmt.Errorf("route table: %w", err)
	}

	describedByKey, err := index(described)
	if err != nil {
		return Drift{}, fmt.Errorf("description: %w", err)
	}

	d := Drift{Undescribed: nil, Unrouted: nil, Mismatch: nil, patterns: map[string]string{}}

	for key := range describedByKey {
		d.patterns[key] = Pattern(describedByKey[key].Method, describedByKey[key].Path)
	}

	for key := range routeByKey {
		route := routeByKey[key]
		d.patterns[key] = Pattern(route.Method, route.Path)

		doc, ok := describedByKey[key]
		if !ok {
			d.Undescribed = append(d.Undescribed, key)

			continue
		}

		// The key ignores the names of wildcards, but a generator turns them
		// into the names of SDK parameters, so the paths must match exactly.
		if !sameOperation(route, doc) {
			d.Mismatch = append(d.Mismatch, key)
		}
	}

	for key := range describedByKey {
		if _, ok := routeByKey[key]; !ok {
			d.Unrouted = append(d.Unrouted, key)
		}
	}

	slices.Sort(d.Undescribed)
	slices.Sort(d.Unrouted)
	slices.Sort(d.Mismatch)

	return d, nil
}

// sameOperation reports whether two operations with the same key agree in
// every field of the contract. The IDs must match too, so a rename of an
// operationId is drift: it renames an SDK method.
func sameOperation(a, b Operation) bool {
	return a.ID == b.ID &&
		a.Path == b.Path &&
		a.Public == b.Public &&
		slices.Equal(a.Statuses, b.Statuses) &&
		sameHeaders(a, b) &&
		slices.Equal(a.Tags, b.Tags) &&
		slices.Equal(sortedQuery(a.Query), sortedQuery(b.Query)) &&
		sameActions(a.Actions, b.Actions) &&
		maps.Equal(a.ActionObjects, b.ActionObjects)
}

// sameHeaders reports whether two operations take and answer the same headers.
func sameHeaders(a, b Operation) bool {
	return a.IdempotencyKey == b.IdempotencyKey &&
		a.IfMatch == b.IfMatch &&
		a.IfMatchRequired == b.IfMatchRequired &&
		a.CreateOnly == b.CreateOnly &&
		a.ETag == b.ETag
}

// index maps the key of each operation to the operation. It refuses an ID
// that two operations share.
func index(ops []Operation) (map[string]Operation, error) {
	byKey := make(map[string]Operation, len(ops))
	byID := make(map[string]string, len(ops))

	for i := range ops {
		op := &ops[i]

		if err := op.Validate(); err != nil {
			return nil, err
		}

		key := op.Key()
		if _, dup := byKey[key]; dup {
			return nil, fmt.Errorf("%w: %s appears twice", ErrInvalidOperation, key)
		}

		if first, dup := byID[op.ID]; dup {
			return nil, fmt.Errorf("%w: operation ID %q is on %s and on %s", ErrInvalidOperation, op.ID, first, key)
		}

		byID[op.ID] = key
		byKey[key] = *op
	}

	return byKey, nil
}

// sameActions reports whether two action lists hold the same actions, in any
// order.
func sameActions(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}

	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)

	return slices.Equal(x, y)
}
