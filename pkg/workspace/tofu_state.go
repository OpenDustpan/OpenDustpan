package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"math/bits"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/ctxread"
)

// Masked state read for the console: a paged resource list and one resource
// of a state version. A read replaces each secret value with a marker that
// holds the value path and never the value (ADR 41 decisions 1 to 3 and 8).

const (
	// maxTofuStateLimit bounds one page of the resource list.
	maxTofuStateLimit = 500
	// defaultTofuStateLimit answers the resource list when the client sends no
	// page size.
	defaultTofuStateLimit = 100
	// encryptedStateKey marks a state file the client encrypted: the plain
	// serial and lineage travel outside the encrypted payload under other
	// keys, and the resources hide inside this envelope.
	encryptedStateKey = "encrypted_data"
	// markerSecretKey and markerPathKey are the fields of a secret marker: a
	// value with markerSecretKey set answers as a secret with its value path
	// in markerPathKey, never as plain text.
	markerSecretKey = "secret"
	markerPathKey   = "path"
)

// SensitiveMarks holds the secret paths of one state version, by resource
// instance address: each entry names the JSON Pointer paths, relative to the
// attributes of that instance, that the json-state rendering of the version
// marked sensitive. It holds no value, only paths.
type SensitiveMarks map[string][]string

// StateResource is one entry of the masked resource list: the address as
// stored, the type, the provider, the module and whether it differs from the
// previous version or is new. Module is "" for the root module.
type StateResource struct {
	Address  string
	Type     string
	Provider string
	Module   string
	Changed  bool
}

// StatePage is one page of the masked resource list. NextCursor names the
// cursor of the next page, or is empty when the page is the last one.
// Incomplete says the server cut the list short of paging, for example when
// the state holds entries the server skips.
type StatePage struct {
	Resources  []StateResource
	NextCursor string
	Incomplete bool
}

// StateInstance is one instance of a masked resource with its attributes.
// Each secret value answers as a marker, never as plain text.
type StateInstance struct {
	Attributes any
}

// StateDetail is one resource with its masked instances. Masked holds the
// value path of each marker in the instances. It is authoritative: a real
// value with the shape of a marker but no entry in Masked is a real value.
type StateDetail struct {
	Address   string
	Type      string
	Provider  string
	Module    string
	Instances []StateInstance
	Masked    []string
}

// StateDiffChanged is one resource present in both versions with a change:
// the address as stored, the resource-relative value paths that changed
// (for example "/attributes/input/value"), and the paths of secrets that
// changed. A secret value is never in the diff: a changed secret is one path
// in ChangedSecrets. The server compares plain values in memory only to
// compute the paths and never answers a value. A path is sensitive when the
// masked read would mask it on either side.
type StateDiffChanged struct {
	Address        string
	ChangedPaths   []string
	ChangedSecrets []string
}

// StateDiff is the diff of two states: the sorted addresses added and
// removed, and the sorted changed resources with their paths. NextCursor
// names the cursor of the next page, or is empty when the page is the last
// one. Incomplete says the server cut the list: entries the server skips, or
// a page cut short of the full diff.
type StateDiff struct {
	Added      []string
	Removed    []string
	Changed    []StateDiffChanged
	NextCursor string
	Incomplete bool
}

// escapeTofuPointerToken escapes one JSON Pointer token (RFC 6901): `~`
// first, then `/`.
func escapeTofuPointerToken(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// decodeState decodes state into a generic object with numbers kept exact.
// The decode reads the document through a reader that checks ctx once for
// each chunk, so a canceled request stops the decode. It returns an error that
// matches the error of ctx then.
func decodeState(ctx context.Context, state []byte) (any, error) {
	dec := json.NewDecoder(ctxread.NewReader(ctx, bytes.NewReader(state)))
	dec.UseNumber()

	var doc any

	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode state: %w", err)
	}

	return doc, nil
}

// decodeBoundedState decodes state like decodeState and refuses a document
// that nests deeper than MaxStateDepth with ErrStateBound. The readers that
// walk the values of a state call it, so a deep document ends before any walk.
// A reader that only counts instances, such as the rollback change, calls
// decodeState: it walks no value, so the depth is no risk for it.
//
// It checks ctx again before the depth walk, so a canceled request does not
// walk the document.
func decodeBoundedState(ctx context.Context, state []byte) (any, error) {
	doc, err := decodeState(ctx, state)
	if err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("decode state: %w", err)
	}

	if !withinDepth(doc, 0) {
		return nil, fmt.Errorf("decode state: %w", ErrStateBound)
	}

	return doc, nil
}

// MaxStateDepth is the deepest nesting of a stored state that a masked read
// walks. Each marker path holds its whole prefix, so the memory of a read
// grows with the depth of each value. Real states nest far less. Both tools
// use this one number.
const MaxStateDepth = 100

// maxMaskWorkBytes bounds the work of one masked read, in bytes. The scan
// charges each value the length of its value path plus maskValueCost, the
// fixed cost of the marker and the map that the walk allocates for it. A
// document under the version size cap can hold millions of small leaves, each
// with a long path, so the depth alone does not bound the work. One budget
// covers the whole read: every instance, both sides of a diff. The scan
// charges it before the walk builds any path or marker.
const maxMaskWorkBytes = 128 << 20

// maskValueCost is the fixed cost, in bytes, that the scan charges for each
// value of a masked read, for the marker that the walk allocates.
const maskValueCost = 256

// maskStepCost is the fixed cost, in bytes, that the walk charges for each
// token that it resolves, besides the length of the token. The route of a
// pointer holds one token for each step.
const maskStepCost = 16

// maskBudget is the work that one masked read has spent. The read creates one
// budget and passes it to every scan and every walk through its maskWork, so
// the bound covers the whole read: all instances, all pointers, both sides of
// a diff.
type maskBudget struct {
	spent int
}

// newMaskBudget returns the budget of one masked read, with nothing spent.
func newMaskBudget() *maskBudget {
	return &maskBudget{spent: 0}
}

// charge adds n bytes to the budget. It returns ErrStateBound when the read
// has spent more than maxMaskWorkBytes.
func (b *maskBudget) charge(n int) error {
	b.spent += n
	if b.spent > maxMaskWorkBytes {
		return ErrStateBound
	}

	return nil
}

// maskWork is the work object of one masked read. The read makes it once and
// passes it to every scan and every walk, as one parameter: the context that
// ends the read, the budget that all instances and all pointers share, and
// the probe that counts the work. The fields are unexported, so a walk cannot
// swap the budget for a fresh one and spend the bound again.
type maskWork struct {
	budget *maskBudget
	probe  *maskProbe
}

// newMaskWork returns the work object of one masked read, with nothing spent.
// A nil probe makes a probe of its own.
func newMaskWork(probe *maskProbe) *maskWork {
	if probe == nil {
		probe = &maskProbe{oneDigest: false, pointers: 0, routeSteps: 0, resolveSteps: 0, digests: 0, comparisons: 0}
	}

	return &maskWork{budget: newMaskBudget(), probe: probe}
}

// step charges one resolved token of a pointer to the budget and counts it.
func (w *maskWork) step(token string) error {
	w.probe.resolveSteps++

	return w.budget.charge(len(token) + maskStepCost)
}

// ErrStateBound reports a state that a masked read refuses. It has three
// causes. The state nests deeper than MaxStateDepth. The masked read would
// spend more than maxMaskWorkBytes bytes. Or a sensitive mark of the state
// cannot be resolved with one rule: the mark has more than MaxStateDepth+1
// tokens, or it names a value below a dynamic wrapper in a way that two
// readings of the wrapper both fit, or that only a second wrapper can reach.
// The state is then neither too deep nor too large, and the error is a
// stateBoundError with its own fixed text. The refusal builds no path and no
// marker, so a hostile document cannot exhaust the memory of the server.
// Match all three causes with errors.Is.
var ErrStateBound = errors.New("state is too deep or too large for a masked read")

// Fixed texts of the causes of ErrStateBound that are not a depth or a size.
// They hold no text of the state, because a mark comes from the state.
const (
	causeMarkNeedsGuess = "a sensitive mark in the state names a value that the server cannot find with one rule"
	causeMarkTooLong    = "a sensitive mark in the state is longer than the depth limit"
)

// stateBoundError is an ErrStateBound with a fixed text for its cause. The
// text holds no pointer and no value of the state.
type stateBoundError struct {
	cause string
}

// Error returns the fixed text of the cause.
func (e *stateBoundError) Error() string { return e.cause }

// Is reports that the error is ErrStateBound, so that the status mapping and
// the log of the handlers match it with errors.Is.
func (e *stateBoundError) Is(target error) bool { return target == ErrStateBound }

// withinDepth reports whether v nests at most MaxStateDepth levels. It stops
// at the first value past the bound, so its own recursion stays bounded.
func withinDepth(v any, depth int) bool {
	if depth > MaxStateDepth {
		return false
	}

	switch typed := v.(type) {
	case map[string]any:
		for _, elem := range typed {
			if !withinDepth(elem, depth+1) {
				return false
			}
		}
	case []any:
		for _, elem := range typed {
			if !withinDepth(elem, depth+1) {
				return false
			}
		}
	default:
		// A scalar adds no level.
	}

	return true
}

// checkInstanceWork returns ErrStateBound when a masked read of the
// attributes of one instance would nest deeper than MaxStateDepth or would
// spend more than maxMaskWorkBytes bytes. It builds no path. It charges the
// budget of work, and the budget is the one of the whole read: every instance
// that the read scans or walks, and both sides of a diff, spend from it.
//
// Defense in depth: the decoder of each masked reader bounds the depth of the
// whole document too; this scan stays so that a new caller of the walk cannot
// skip the bound, and it adds the path-byte bound that the decoder does not
// have.
func checkInstanceWork(ctx context.Context, work *maskWork, instance map[string]any, resource, position int) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("scan instance: %w", err)
	}

	attributes := instance["attributes"]
	if attributes == nil {
		return nil
	}

	prefix := len(tofuAttributesBase(resource, position))

	return scanMaskWork(attributes, prefix, 0, work.budget)
}

// checkValueWork returns ErrStateBound when a value that a reveal answers,
// below the value path path, would nest deeper than MaxStateDepth or would
// spend more than maxMaskWorkBytes bytes. It charges the budget of work.
func checkValueWork(work *maskWork, value any, path string) error {
	return scanMaskWork(value, len(path), 0, work.budget)
}

// scanMaskWork charges budget for each value under v.
func scanMaskWork(v any, prefix, depth int, budget *maskBudget) error {
	if depth > MaxStateDepth {
		return ErrStateBound
	}

	switch typed := v.(type) {
	case map[string]any:
		for key, elem := range typed {
			length := prefix + 1 + len(key) + strings.Count(key, "~") + strings.Count(key, "/")

			if err := scanMaskChild(elem, length, depth, budget); err != nil {
				return err
			}
		}
	case []any:
		for i, elem := range typed {
			if err := scanMaskChild(elem, prefix+1+len(strconv.Itoa(i)), depth, budget); err != nil {
				return err
			}
		}
	default:
		// A scalar has no child.
	}

	return nil
}

// scanMaskChild charges the path of one child of length bytes and the cost of
// its marker, then scans it.
func scanMaskChild(elem any, length, depth int, budget *maskBudget) error {
	if err := budget.charge(length + maskValueCost); err != nil {
		return err
	}

	return scanMaskWork(elem, length, depth+1, budget)
}

// tofuAttributesBase returns the value path of the attributes of one instance.
func tofuAttributesBase(resource, position int) string {
	return "/resources/" + strconv.Itoa(resource) + "/instances/" + strconv.Itoa(position) + "/attributes"
}

// IsClientEncrypted reports whether state is exactly the encryption envelope
// of a state that the client encrypted: the members meta, encrypted_data and
// encryption_version of OpenTofu, with the plain serial and lineage. The
// resources hide inside the envelope, so the resource routes cannot read it.
// The outputs list still works, because the server keeps the outputs the
// client declared at creation.
//
// A state with no encrypted_data member is plaintext and gives false. The
// check fails closed on an input that it cannot classify, and never answers
// "not encrypted" for it: not valid JSON, a document that is not a JSON
// object, a document that has encrypted_data and a member outside the
// envelope, an envelope whose members have another kind of value, and an
// envelope with a version value other than v0. Each of these fails with an
// error that wraps ErrInvalidState. A document that has encrypted_data and any
// other shape is a look-alike: the server must not read it as encrypted,
// because that would hide its resources from the gates, and it must not read
// it as plaintext, because the client may hold the key.
func IsClientEncrypted(state []byte) (bool, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(state, &doc); err != nil || doc == nil {
		return false, fmt.Errorf("%w: state is not a JSON object", ErrInvalidState)
	}

	if _, has := doc[encryptedStateKey]; !has {
		return false, nil
	}

	if err := checkEnvelopeShape(doc); err != nil {
		return false, fmt.Errorf("%w: state has %s and %w", ErrInvalidState, encryptedStateKey, err)
	}

	return true, nil
}

// The top-level members of the state that OpenTofu encrypts on the client: the
// envelope, and the plain serial and lineage that a backend needs to order
// versions.
const (
	stateKeySerial  = "serial"
	stateKeyLineage = "lineage"
	stateKeyMeta    = "meta"
	stateKeyVersion = "encryption_version"
	// stateEncryptionVersion is the only encryption_version value the check
	// knows. An envelope with another value may hold another shape, so the
	// check refuses it.
	stateEncryptionVersion = "v0"
)

// isEnvelopeKey reports whether k is a member of the encryption envelope.
func isEnvelopeKey(k string) bool {
	switch k {
	case stateKeySerial, stateKeyLineage, stateKeyMeta, encryptedStateKey, stateKeyVersion:
		return true
	default:
		return false
	}
}

// errNotEnvelope is the cause of a document that has encrypted_data and is not
// the encryption envelope.
var errNotEnvelope = errors.New("is not an encryption envelope")

// checkEnvelopeShape checks the members of a document that has encrypted_data:
// no member outside the envelope, the three members of the envelope with their
// kinds, the known version value, and the plain serial and lineage with theirs.
func checkEnvelopeShape(doc map[string]json.RawMessage) error {
	if err := checkEnvelopeMembers(doc); err != nil {
		return err
	}

	if err := checkEnvelopeVersion(doc); err != nil {
		return err
	}

	return checkEnvelopePlainKeys(doc)
}

// checkEnvelopeMembers checks that no member sits outside the envelope and
// that the three members of the envelope have their kinds.
func checkEnvelopeMembers(doc map[string]json.RawMessage) error {
	for k := range doc {
		if !isEnvelopeKey(k) {
			return fmt.Errorf("%w: the member %q", errNotEnvelope, k)
		}
	}

	kinds := map[string]byte{encryptedStateKey: '"', stateKeyMeta: '{', stateKeyVersion: '"'}
	for k, first := range kinds {
		if !rawIsKind(doc[k], first) {
			return fmt.Errorf("%w: the member %q has another kind of value", errNotEnvelope, k)
		}
	}

	return nil
}

// checkEnvelopeVersion checks the version value of the envelope.
func checkEnvelopeVersion(doc map[string]json.RawMessage) error {
	// Defense in depth: the kind check of checkEnvelopeMembers already refuses
	// a version that is not text. This check stays so that the value is
	// compared only after it decoded, and a new member cannot reach the
	// comparison unchecked.
	var version string
	if err := json.Unmarshal(doc[stateKeyVersion], &version); err != nil || version != stateEncryptionVersion {
		return fmt.Errorf("%w: the encryption version is not %s", errNotEnvelope, stateEncryptionVersion)
	}

	return nil
}

// checkEnvelopePlainKeys checks the plain serial and lineage members of the
// envelope.
func checkEnvelopePlainKeys(doc map[string]json.RawMessage) error {
	if raw, ok := doc[stateKeyLineage]; ok && !rawIsKind(raw, '"') {
		return fmt.Errorf("%w: the lineage is not text", errNotEnvelope)
	}

	if raw, ok := doc[stateKeySerial]; ok && (len(raw) == 0 || raw[0] < '0' || raw[0] > '9') {
		return fmt.Errorf("%w: the serial is not a number", errNotEnvelope)
	}

	return nil
}

// rawIsKind reports whether the JSON value raw starts with first: a quote for a
// string, a brace for an object.
func rawIsKind(raw json.RawMessage, first byte) bool {
	t := bytes.TrimSpace(raw)

	return len(t) > 0 && t[0] == first
}

// tofuResourceEntry is one parsed resource of a state file with its position.
type tofuResourceEntry struct {
	obj   map[string]any
	index int
}

// tofuStateResources reads the resources array of doc. Entries that are not
// objects with a string type and name are skipped; the second result says
// whether the document held entries the server skipped.
func tofuStateResources(doc any) ([]tofuResourceEntry, bool) {
	top, ok := doc.(map[string]any)
	if !ok {
		return nil, true
	}

	raw := top["resources"]
	if raw == nil {
		return nil, false
	}

	list, ok := raw.([]any)
	if !ok {
		return nil, true
	}

	var entries []tofuResourceEntry

	skipped := false

	for i, elem := range list {
		obj, ok := elem.(map[string]any)
		if !ok {
			skipped = true

			continue
		}

		if tofuField(obj, "type") == "" || tofuField(obj, "name") == "" {
			skipped = true

			continue
		}

		entries = append(entries, tofuResourceEntry{obj: obj, index: i})
	}

	return entries, skipped
}

// tofuField reads one string field of a resource, or "" when the field is
// missing or of another shape.
func tofuField(obj map[string]any, key string) string {
	text, ok := obj[key].(string)
	if !ok {
		return ""
	}

	return text
}

// tofuResourceBase is the address of a resource without an instance index:
// the module prefix, the data prefix for data resources, and the type and
// name. The empty module is the root module.
func tofuResourceBase(obj map[string]any) string {
	var base strings.Builder

	if module := tofuField(obj, "module"); module != "" {
		base.WriteString(module)
		base.WriteString(".")
	}

	if tofuField(obj, modeFieldName) == dataModeName {
		base.WriteString("data.")
	}

	base.WriteString(tofuField(obj, "type"))
	base.WriteString(".")
	base.WriteString(tofuField(obj, "name"))

	return base.String()
}

// tofuInstanceAddress is the address of one instance of a resource: the
// resource base with the index key of a count or for_each instance. A single
// instance carries no suffix.
func tofuInstanceAddress(obj, instance map[string]any) string {
	base := tofuResourceBase(obj)

	key, ok := instance["index_key"]
	if !ok || key == nil {
		return base
	}

	switch typed := key.(type) {
	case json.Number:
		return base + "[" + typed.String() + "]"
	case string:
		return base + "[" + strconv.Quote(typed) + "]"
	default:
		return base
	}
}

// tofuInstances reads the instances array of a resource. Entries that are
// not objects are skipped.
func tofuInstances(obj map[string]any) []map[string]any {
	raw, ok := obj["instances"].([]any)
	if !ok {
		return nil
	}

	var out []map[string]any

	for _, elem := range raw {
		instance, ok := elem.(map[string]any)
		if !ok {
			continue
		}

		out = append(out, instance)
	}

	return out
}

// checkTofuInstanceShapes refuses a resource whose instances the masking
// cannot read as it is: an instances value that is no array, an instance that
// is no object, or attributes that are no object while kept marks or
// sensitive_attributes name paths in them. It fails closed with
// ErrUnreadableState. The text names no resource, key or value.
func checkTofuInstanceShapes(obj map[string]any, marks SensitiveMarks) error {
	raw, present := obj["instances"]
	if !present {
		return nil
	}

	list, ok := raw.([]any)
	if !ok {
		return fmt.Errorf("%w: instances is not an array", ErrUnreadableState)
	}

	for _, elem := range list {
		instance, ok := elem.(map[string]any)
		if !ok {
			return fmt.Errorf("%w: an instance is not an object", ErrUnreadableState)
		}

		attributes := instance["attributes"]
		if _, isObject := attributes.(map[string]any); isObject || attributes == nil {
			continue
		}

		_, hasSensitive := instance["sensitive_attributes"]
		if len(marks) > 0 || hasSensitive {
			return fmt.Errorf("%w: attributes is not an object", ErrUnreadableState)
		}
	}

	return nil
}

// tofuFingerprint returns the comparison shape of one resource instance: the
// raw attributes as encoded. A changed secret still reads changed: the
// comparison never leaks a value, only the changed flag of the list.
func tofuFingerprint(instance map[string]any) string {
	raw, err := json.Marshal(instance["attributes"])
	if err != nil {
		return fmt.Sprintf("%v", instance["attributes"])
	}

	return string(raw)
}

// tofuOffset parses a list cursor: "" starts at the first resource.
func tofuOffset(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}

	n, err := strconv.Atoi(cursor)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%w: resource cursor %q", ErrInvalidState, cursor)
	}

	return n, nil
}

// tofuLimit normalizes a page size: zero or negative means the default page.
func tofuLimit(size int) (int, error) {
	if size <= 0 {
		return defaultTofuStateLimit, nil
	}

	if size > maxTofuStateLimit {
		return 0, fmt.Errorf("%w: resource page size %d, want 1 to %d", ErrInvalidState, size, maxTofuStateLimit)
	}

	return size, nil
}

// previousTofuFingerprints maps each resource address of previous to the
// fingerprints of its instances, or holds nothing when previous is nil or
// parses no resources. A previous state that nests deeper than MaxStateDepth
// answers ErrStateBound: the list refuses, and does not read every resource
// as new. A previous state that does not decode for another reason holds
// nothing. The read checks ctx in the decode and before each entry, and stops
// with the error of ctx when ctx has ended: a canceled read is not a previous
// state that does not decode.
func previousTofuFingerprints(ctx context.Context, previous []byte) (map[string][]string, error) {
	marks := map[string][]string{}

	if len(previous) == 0 {
		return marks, nil
	}

	doc, err := decodeBoundedState(ctx, previous)
	if err != nil {
		if errors.Is(err, ErrStateBound) || ctxread.Ended(err) {
			return nil, fmt.Errorf("read previous state: %w", err)
		}

		return marks, nil
	}

	entries, _ := tofuStateResources(doc)

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("read previous state: %w", err)
		}

		base := tofuResourceBase(entry.obj)

		for _, instance := range tofuInstances(entry.obj) {
			marks[base] = append(marks[base], tofuFingerprint(instance))
		}
	}

	return marks, nil
}

// tofuChanged reports whether a resource is new or differs from previous:
// an address the previous state holds with other fingerprints reads changed.
func tofuChanged(base string, instances []map[string]any, marks map[string][]string) bool {
	want, ok := marks[base]
	if !ok {
		return true
	}

	if len(want) != len(instances) {
		return true
	}

	got := make([]string, 0, len(instances))
	for _, instance := range instances {
		got = append(got, tofuFingerprint(instance))
	}

	slices.Sort(got)
	sorted := append([]string(nil), want...)
	slices.Sort(sorted)

	return !slices.Equal(got, sorted)
}

// matchTofuFilter reports whether a resource matches the list filter: an
// empty filter matches every resource, otherwise the filter is a substring
// of the address or of the resource type. It never matches attribute values.
func matchTofuFilter(address, typ, filter string) bool {
	if filter == "" {
		return true
	}

	return strings.Contains(address, filter) || strings.Contains(typ, filter)
}

// StateListQuery names one page of a resource list: Cursor is "" or the
// NextCursor of an earlier page, Size is the page size or zero for the default
// page, and Filter is a substring of the address or of the resource type, or
// "" for no filter.
type StateListQuery struct {
	Cursor string
	Size   int
	Filter string
}

// ListStateResources returns the page q of the masked resource list of the
// current state. Previous is the state of the previous version, or nil when
// there is none: every resource then counts as new. The list answers the
// structure with no attribute value, so it needs no marks. Cursor is "" or
// the NextCursor of an earlier page; size is the page size, or zero for the
// default page. Filter is a substring of the address or of the resource
// type, or "" for no filter: it never matches attribute values. Resources
// keep the order of the state; matching across versions uses the address.
// Paging applies after the filter, so a page holds only matching resources.
//
// The list checks ctx in the decode of each document and once for each
// resource that it walks, so a canceled request stops the work. It returns an
// error that matches the error of ctx then.
func ListStateResources(ctx context.Context, current, previous []byte, q StateListQuery) (StatePage, error) {
	cursor, size, filter := q.Cursor, q.Size, q.Filter

	offset, err := tofuOffset(cursor)
	if err != nil {
		return StatePage{}, err
	}

	limit, err := tofuLimit(size)
	if err != nil {
		return StatePage{}, err
	}

	doc, err := decodeBoundedState(ctx, current)
	if err != nil {
		return StatePage{}, err
	}

	entries, skipped := tofuStateResources(doc)
	if entries == nil && skipped {
		return StatePage{Resources: []StateResource{}, NextCursor: "", Incomplete: true}, nil
	}

	fingerprints, err := previousTofuFingerprints(ctx, previous)
	if err != nil {
		return StatePage{}, err
	}

	summaries := make([]StateResource, 0, len(entries))

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return StatePage{}, fmt.Errorf("list resources: %w", err)
		}

		address := tofuResourceBase(entry.obj)
		typ := tofuField(entry.obj, "type")

		if !matchTofuFilter(address, typ, filter) {
			continue
		}

		instances := tofuInstances(entry.obj)
		summaries = append(summaries, StateResource{
			Address:  address,
			Type:     typ,
			Provider: tofuField(entry.obj, "provider"),
			Module:   tofuField(entry.obj, "module"),
			Changed:  tofuChanged(address, instances, fingerprints),
		})
	}

	page := StatePage{Resources: []StateResource{}, NextCursor: "", Incomplete: skipped}

	if offset >= len(summaries) {
		return page, nil
	}

	end := min(offset+limit, len(summaries))
	page.Resources = summaries[offset:end]

	if end < len(summaries) {
		page.NextCursor = strconv.Itoa(end)
	}

	return page, nil
}

// ctyPathToPointer renders one cty path of sensitive_attributes as a JSON
// Pointer relative to the attributes. Each step is an attribute name, an
// array index, or one cty path step object of the state file: get_attr with
// a string value names an attribute, index with a numeric value names an
// array position and with a string value names a map key. Older states may
// hold the step directly as a string or a number. A path of another shape
// reports false.
func ctyPathToPointer(path []any) (string, bool) {
	var base strings.Builder

	for _, step := range path {
		token, ok := ctyStepToken(step)
		if !ok {
			return "", false
		}

		base.WriteString("/")
		base.WriteString(escapeTofuPointerToken(token))
	}

	return base.String(), true
}

// ctyStepToken renders one cty path step as a pointer token: a plain string
// or number step, or a step object the CLI writes. An index step with a
// numeric value answers the decimal position.
func ctyStepToken(step any) (string, bool) {
	switch typed := step.(type) {
	case string:
		return typed, true
	case json.Number:
		return typed.String(), true
	case map[string]any:
		return ctyObjectToken(typed)
	default:
		return "", false
	}
}

// ctyObjectToken renders one cty path step object as a pointer token: a
// get_attr step with a string value, or an index step with a numeric or
// string value. A step of another type reports false.
func ctyObjectToken(step map[string]any) (string, bool) {
	kind, ok := step["type"].(string)
	if !ok {
		return "", false
	}

	switch kind {
	case "get_attr":
		name, ok := step["value"].(string)
		if !ok {
			return "", false
		}

		return name, true
	case "index":
		switch key := step["value"].(type) {
		case json.Number:
			return key.String(), true
		case string:
			return key, true
		default:
			return "", false
		}
	default:
		return "", false
	}
}

// tofuSensitivePointers returns the attribute-relative JSON Pointers that
// the instance marks sensitive: each path of sensitive_attributes, and each
// kept mark of the instance address or its resource base.
func tofuSensitivePointers(instance map[string]any, address, base string, marks SensitiveMarks) []string {
	var out []string

	if raw, ok := instance["sensitive_attributes"].([]any); ok {
		for _, elem := range raw {
			steps, ok := elem.([]any)
			if !ok {
				continue
			}

			if pointer, ok := ctyPathToPointer(steps); ok {
				out = append(out, pointer)
			}
		}
	}

	for _, key := range []string{address, base} {
		out = append(out, marks[key]...)
	}

	return out
}

// newTofuMarker returns a secret marker for path: a value that answers as a
// secret with its value path, never as plain text.
func newTofuMarker(path string) map[string]any {
	return map[string]any{markerSecretKey: true, markerPathKey: path}
}

// splitPointer renders a relative pointer as unescaped tokens.
func splitPointer(relative string) []string {
	tokens := strings.Split(strings.TrimPrefix(relative, "/"), "/")

	unescaped := make([]string, 0, len(tokens))
	for _, token := range tokens {
		unescaped = append(unescaped, strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~"))
	}

	return unescaped
}

// dynamicWrapperSize is the key count of a wrapped dynamic value: "value"
// and "type".
const dynamicWrapperSize = 2

// isDynamicWrapper reports whether obj is a dynamic value of the state file:
// an object the CLI stores as its value under "value" with its type under
// "type", as for the input and the output of a terraform_data resource. The
// json-state rendering answers the value unwrapped, so a mark below such an
// object names the path inside the wrapped value.
func isDynamicWrapper(obj map[string]any) bool {
	if len(obj) != dynamicWrapperSize {
		return false
	}

	_, hasValue := obj["value"]

	_, hasType := obj["type"]

	return hasValue && hasType
}

// routeStep reads one token of a pointer under node: a key of an object, or
// the index of an array parsed with strconv.Atoi. It returns the child and
// the canonical token of the step, which is the key or the decimal index. A
// missing key, an index out of range and a scalar node read as no step.
func routeStep(node any, token string) (any, string, bool) {
	switch typed := node.(type) {
	case map[string]any:
		next, present := typed[token]

		return next, token, present
	case []any:
		index, err := strconv.Atoi(token)
		if err != nil || index < 0 || index >= len(typed) {
			return nil, "", false
		}

		return typed[index], strconv.Itoa(index), true
	default:
		return nil, "", false
	}
}

// physicalRoute is the result of a walk by physical steps: the route, whether
// the node holds the path, and whether the walk met a dynamic wrapper before
// the last token, which the pointer could only pass with a second transparent
// wrapper.
type physicalRoute struct {
	route      []string
	ok         bool
	metWrapper bool
}

// routePhysical resolves tokens under node by physical steps only: no dynamic
// wrapper is transparent. It appends the canonical token of each step to
// route and charges each step to the budget of work.
func routePhysical(work *maskWork, node any, tokens, route []string) (physicalRoute, error) {
	metWrapper := false

	for i, token := range tokens {
		if err := work.step(token); err != nil {
			return physicalRoute{route: nil, ok: false, metWrapper: false}, err
		}

		next, key, ok := routeStep(node, token)
		if !ok {
			return physicalRoute{route: nil, ok: false, metWrapper: metWrapper}, nil
		}

		route = append(route, key)
		node = next

		if wrapped, isMap := next.(map[string]any); isMap && i < len(tokens)-1 && isDynamicWrapper(wrapped) {
			metWrapper = true
		}
	}

	return physicalRoute{route: route, ok: true, metWrapper: metWrapper}, nil
}

// tokenRoute is the result of the resolution of a pointer. When resolved is
// false the node does not hold the path. When fellBack is true the pointer met
// a dynamic wrapper that it could not resolve, and route is the route to the
// first wrapper that the walk met, which may be empty when the start node is
// that wrapper. The mask then replaces the whole wrapper, and the reveal
// refuses the pointer, because the route names more than the pointer does.
type tokenRoute struct {
	route    []string
	resolved bool
	fellBack bool
}

// unresolvedRoute is the result for a node that does not hold the path.
func unresolvedRoute() tokenRoute {
	return tokenRoute{route: nil, resolved: false, fellBack: false}
}

// routeTokens returns the physical route of tokens under node, or an
// unresolved result when the node does not hold the path under any reading. It
// resolves each pointer once, with no search that backs up: the walk takes
// physical steps, and the first object that is a dynamic wrapper decides the
// rest. The start node, an object member and a list element are all checked
// for it, so a wrapper has one rule wherever it stands. At most one wrapper is
// transparent for each pointer. A wrapper whose own member the next token
// names reads as a plain object when only that reading resolves the rest of
// the pointer, and else the wrapper is transparent: one extra "value" step enters the
// wrapped value. The rest of the pointer then resolves with physical steps
// only. The work of a pointer is at most twice its length, and each step is
// charged to the budget of work. A pointer of more than MaxStateDepth+1
// tokens fails with ErrStateBound before any step, because no state that the
// read accepts holds such a path. List indexes parse with Atoi. The route
// holds the keys read from objects, the decimal index of each list step, and
// the extra "value" step when the wrapper rule applies. Fail closed: when both
// tries resolve the pointer, or when neither does and a try met a second
// wrapper, the result is the route to the first wrapper with fellBack set,
// never an unresolved result. No tokens is an empty route and resolved. It never
// changes the tree.
func routeTokens(work *maskWork, node any, tokens []string) (tokenRoute, error) {
	if len(tokens) > MaxStateDepth+1 {
		return unresolvedRoute(), &stateBoundError{cause: causeMarkTooLong}
	}

	route := make([]string, 0, len(tokens)+1)

	if wrapped, isMap := node.(map[string]any); len(tokens) > 0 && isMap && isDynamicWrapper(wrapped) {
		return routeWrapper(work, wrapped, tokens, route)
	}

	for i, token := range tokens {
		if err := work.step(token); err != nil {
			return unresolvedRoute(), err
		}

		next, key, ok := routeStep(node, token)
		if !ok {
			return unresolvedRoute(), nil
		}

		route = append(route, key)
		node = next

		if i == len(tokens)-1 {
			return tokenRoute{route: route, resolved: true, fellBack: false}, nil
		}

		if wrapped, isMap := next.(map[string]any); isMap && isDynamicWrapper(wrapped) {
			return routeWrapper(work, wrapped, tokens[i+1:], route)
		}
	}

	return tokenRoute{route: route, resolved: true, fellBack: false}, nil
}

// routeWrapper resolves rest below the dynamic wrapper wrapped, which sits at
// route. It tries the wrapper as a plain object when the first token of rest
// is a member of the wrapper. It tries the wrapper as transparent, with one
// extra "value" step. Both tries take physical steps only, so no pointer takes
// a second wrapper and the work does not grow with the product of the depth
// and the count of wrappers.
//
// Fail closed, ambiguous pointer: when the first token is a member of the
// wrapper and both tries resolve the pointer, the pointer may name the member
// of the wrapper or the value inside it, and the read cannot tell which one a
// mark names. The result then ends at the wrapper with fellBack set. The mask
// covers the whole wrapper and the reveal refuses it.
//
// Fail closed, second wrapper: when no try resolves the pointer and a try met
// a second dynamic wrapper, the pointer may name a value that only a second
// wrapper reaches. The result then also ends at the wrapper with fellBack set.
//
// The read never answers a value that a mark may name, and it answers no more
// than the one wrapper of the pointer.
func routeWrapper(work *maskWork, wrapped map[string]any, rest, route []string) (tokenRoute, error) {
	var first physicalRoute

	_, member := wrapped[rest[0]]
	if member {
		var err error

		first, err = routePhysical(work, wrapped, rest, route)
		if err != nil {
			return tokenRoute{route: first.route, resolved: false, fellBack: false}, err
		}
	}

	second, err := routePhysical(work, wrapped["value"], rest, append(slices.Clip(route), "value"))
	if err != nil {
		return tokenRoute{route: second.route, resolved: false, fellBack: false}, err
	}

	if first.ok && second.ok {
		return tokenRoute{route: route, resolved: true, fellBack: true}, nil
	}

	if first.ok {
		return tokenRoute{route: first.route, resolved: true, fellBack: false}, nil
	}

	if second.ok {
		return tokenRoute{route: second.route, resolved: true, fellBack: false}, nil
	}

	inner, innerIsMap := wrapped["value"].(map[string]any)
	if first.metWrapper || second.metWrapper || (innerIsMap && isDynamicWrapper(inner)) {
		return tokenRoute{route: route, resolved: true, fellBack: true}, nil
	}

	return unresolvedRoute(), nil
}

// routeSet holds the physical routes that a mask applied, as a trie of
// tokens. A lookup walks at most the length of the route, so the check of one
// pointer does not grow with the count of applied routes.
type routeSet struct {
	root routeNode
}

// routeNode is one token of a routeSet. applied is true when a route ends here.
type routeNode struct {
	applied  bool
	children map[string]*routeNode
}

// add records route as applied.
func (s *routeSet) add(route []string) {
	node := &s.root

	for _, token := range route {
		if node.children == nil {
			node.children = map[string]*routeNode{}
		}

		next, ok := node.children[token]
		if !ok {
			next = &routeNode{applied: false, children: nil}
			node.children[token] = next
		}

		node = next
	}

	node.applied = true
}

// below reports whether route sits strictly below an applied route: an
// applied route is a proper prefix of route. It returns the count of tokens
// that it compared, so the caller can charge the work.
func (s *routeSet) below(route []string) (bool, int) {
	node := &s.root
	steps := 0

	for i, token := range route {
		if i > 0 && node.applied {
			return true, steps
		}

		next, ok := node.children[token]
		if !ok {
			return false, steps
		}

		steps++
		node = next
	}

	return false, steps
}

// lookupRoute returns the value at the physical route under node, or false
// when the node does not hold it. The route comes from routeTokens, so the
// lookup follows the same steps as the mask, with no wrapper rule of its own.
func lookupRoute(node any, route []string) (any, bool) {
	for _, token := range route {
		next, _, ok := routeStep(node, token)
		if !ok {
			return nil, false
		}

		node = next
	}

	return node, true
}

// maskRoute replaces the value at the physical route under node with a marker
// for path, and reports whether it replaced anything. A route that the node
// does not hold, and the empty route, replace nothing.
func maskRoute(node any, route []string, path string) bool {
	if len(route) == 0 {
		return false
	}

	parent, ok := lookupRoute(node, route[:len(route)-1])
	if !ok {
		return false
	}

	last := route[len(route)-1]

	switch typed := parent.(type) {
	case map[string]any:
		if _, present := typed[last]; !present {
			return false
		}

		typed[last] = newTofuMarker(path)

		return true
	case []any:
		index, err := strconv.Atoi(last)
		if err != nil || index < 0 || index >= len(typed) {
			return false
		}

		typed[index] = newTofuMarker(path)

		return true
	default:
		return false
	}
}

// lookupTokens returns the value at tokens under node, or false when the node
// does not hold the path. It resolves the tokens once, like the mask, and
// charges the steps to the budget of work. The caller snapshots what a mark
// masks with it. A pointer that fell back to its wrapper names no value of
// its own, so it reads as not found: the reveal never answers the whole
// wrapper for one pointer.
func lookupTokens(work *maskWork, node any, tokens []string) (any, bool, error) {
	resolved, err := routeTokens(work, node, tokens)
	if err != nil || !resolved.resolved || resolved.fellBack {
		return nil, false, err
	}

	value, found := lookupRoute(node, resolved.route)

	return value, found, nil
}

// propagableSecret reports whether a masked value propagates to its
// duplicates: a non-empty string or a non-empty object or array. A duplicate
// of such a value answers masked too, so a derived copy no mark names still
// reads as a marker. Bare numbers, booleans and nulls rely on their explicit
// marks: their duplicates stay plain.
func propagableSecret(value any) bool {
	switch typed := value.(type) {
	case string:
		return typed != ""
	case map[string]any:
		return len(typed) > 0
	case []any:
		return len(typed) > 0
	default:
		return false
	}
}

// secretIndex finds the values that duplicate a masked secret with one lookup
// for each value. A container must not change after the index digests it: the
// memo keeps its digest by its address. The duplicate pass replaces only
// children that the index does not digest again, because it checks a child
// before it replaces it and never asks for the digest of the parent after
// that. It holds the secrets without duplicates, grouped by a
// digest that a seed makes unpredictable for the writer of a state. A digest
// match is checked with reflect.DeepEqual, so a collision cannot mask a value
// that is not a duplicate. The earlier pass compared each value with each
// secret, so its work grew with the product of the two counts.
type secretIndex struct {
	seed     maphash.Seed
	byDigest map[uint64][]any
	// memo holds the digest of each container that the index has digested, by
	// the identity of the container. A container is digested once, bottom-up,
	// so the digests of a whole tree cost one walk of the tree. Each entry
	// holds the container too, so the address of the container stays in use
	// while the index lives and no other container can take it.
	memo map[containerID]memoEntry
	// probe counts the work of the index and holds the hook of the tests.
	probe *maskProbe
}

// containerID is the identity of one map or list of a decoded document.
type containerID struct {
	pointer uintptr
	length  int
	isMap   bool
}

// memoEntry is the digest of one container with the container itself. The
// reference pins the container: the garbage collector cannot free it and
// reuse its address for another container of the same length, which would
// read the digest of the old container from the memo.
type memoEntry struct {
	sum uint64
	ref any
}

// maskProbe counts the work of one maskTofuInstance call. A test reads the
// counts, so a proof of linear work does not depend on the clock. The test
// code sets oneDigest through the constructors of the test export; no server
// code sets it, and no context value carries it.
type maskProbe struct {
	// oneDigest gives every value the digest 0, so the equality check is the
	// only guard against a collision.
	oneDigest bool
	// pointers counts the sensitive pointers that the mask pass visited.
	pointers int
	// routeSteps counts the tokens that the applied-route lookups compared.
	routeSteps int
	// resolveSteps counts the tokens that the pointer resolution walked.
	resolveSteps int
	// digests counts the values that the index digested; a memo hit is free.
	digests int
	// comparisons counts the deep equality checks of the duplicate pass.
	comparisons int
}

// newSecretIndex returns the index of secrets. A secret that equals an
// earlier one adds nothing.
func newSecretIndex(work *maskWork, secrets []any) *secretIndex {
	probe := work.probe
	index := &secretIndex{
		seed:     maphash.MakeSeed(),
		byDigest: map[uint64][]any{},
		memo:     map[containerID]memoEntry{},
		probe:    probe,
	}

	for _, secret := range secrets {
		digest := index.digest(secret)

		known := slices.ContainsFunc(index.byDigest[digest], func(other any) bool {
			probe.comparisons++

			return reflect.DeepEqual(other, secret)
		})
		if !known {
			index.byDigest[digest] = append(index.byDigest[digest], secret)
		}
	}

	return index
}

// Digest tags: each type of value starts from another number, so a string and
// a number with the same text do not share a digest.
const (
	digestTagString uint64 = 0x9e3779b97f4a7c15
	digestTagNumber uint64 = 0xc2b2ae3d27d4eb4f
	digestTagMap    uint64 = 0x165667b19e3779f9
	digestTagList   uint64 = 0x27d4eb2f165667c5
	digestTrue      uint64 = 0x94d049bb133111eb
	digestFalse     uint64 = 0xbf58476d1ce4e5b9
	digestNull      uint64 = 0x2545f4914f6cdd1d
	digestMultiply  uint64 = 0xff51afd7ed558ccd
	digestRotate           = 23
)

// mixDigest combines two digests, and depends on their order.
func mixDigest(a, b uint64) uint64 {
	return (bits.RotateLeft64(a, digestRotate)*digestMultiply ^ b) * digestMultiply
}

// digest returns the digest of v. Equal values have equal digests: the digest
// of a map does not depend on the order of its keys. The digest of each
// container is computed once and kept, so the digests of a node and of all
// its descendants cost one walk of the node.
func (x *secretIndex) digest(v any) uint64 {
	if x.probe.oneDigest {
		return 0
	}

	switch typed := v.(type) {
	case string:
		x.probe.digests++

		return mixDigest(digestTagString, maphash.String(x.seed, typed))
	case json.Number:
		x.probe.digests++

		return mixDigest(digestTagNumber, maphash.String(x.seed, string(typed)))
	case bool:
		x.probe.digests++

		if typed {
			return digestTrue
		}

		return digestFalse
	case nil:
		x.probe.digests++

		return digestNull
	case map[string]any:
		return x.digestMap(typed)
	case []any:
		return x.digestList(typed)
	default:
		x.probe.digests++

		return maphash.String(x.seed, fmt.Sprintf("%T:%v", v, v))
	}
}

// digestMap returns the digest of doc, from the memo when it has one.
func (x *secretIndex) digestMap(doc map[string]any) uint64 {
	id := containerID{pointer: reflect.ValueOf(doc).Pointer(), length: len(doc), isMap: true}
	if entry, ok := x.memo[id]; ok {
		return entry.sum
	}

	x.probe.digests++

	sum := mixDigest(digestTagMap, uint64(len(doc)))

	for key, elem := range doc {
		sum += mixDigest(maphash.String(x.seed, key), x.digest(elem))
	}

	x.memo[id] = memoEntry{sum: sum, ref: doc}

	return sum
}

// digestList returns the digest of list, from the memo when it has one.
func (x *secretIndex) digestList(list []any) uint64 {
	if len(list) == 0 {
		x.probe.digests++

		return mixDigest(digestTagList, 0)
	}

	id := containerID{pointer: reflect.ValueOf(list).Pointer(), length: len(list), isMap: false}
	if entry, ok := x.memo[id]; ok {
		return entry.sum
	}

	x.probe.digests++

	sum := mixDigest(digestTagList, uint64(len(list)))

	for _, elem := range list {
		sum = mixDigest(sum, x.digest(elem))
	}

	x.memo[id] = memoEntry{sum: sum, ref: list}

	return sum
}

// duplicates reports whether child equals a masked secret. A secret is a
// string, an object or an array, so a value of another type never matches.
func (x *secretIndex) duplicates(child any) bool {
	switch child.(type) {
	case string, map[string]any, []any:
	default:
		return false
	}

	return slices.ContainsFunc(x.byDigest[x.digest(child)], func(secret any) bool {
		x.probe.comparisons++

		return reflect.DeepEqual(child, secret)
	})
}

// duplicatePass is the state of one maskDuplicates walk: the index of the
// masked secrets, the paths already masked, and the collector of each new
// marker path.
type duplicatePass struct {
	index  *secretIndex
	seen   map[string]bool
	masked *[]string
}

// maskDuplicateAt replaces child with a marker for path when it duplicates a
// masked secret, and reports whether it replaced anything.
func (p *duplicatePass) maskDuplicateAt(child any, path string) bool {
	if p.seen[path] {
		return false
	}

	if !p.index.duplicates(child) {
		return false
	}

	*p.masked = append(*p.masked, path)

	return true
}

// maskDuplicates masks every value under node that duplicates a masked
// secret: the CLI copies a sensitive input into a derived attribute the
// rendering does not mark, as the output of a terraform_data resource, so
// the copy answers masked too. Path is the value path of node. It checks the
// context of work at each container and stops with its error.
func (p *duplicatePass) maskDuplicates(ctx context.Context, work *maskWork, node any, path string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("mask duplicates: %w", err)
	}

	switch typed := node.(type) {
	case map[string]any:
		return p.maskDuplicateMap(ctx, work, typed, path)
	case []any:
		return p.maskDuplicateList(ctx, work, typed, path)
	default:
		return nil
	}
}

// maskDuplicateMap masks each duplicating entry of doc.
func (p *duplicatePass) maskDuplicateMap(ctx context.Context, work *maskWork, doc map[string]any, path string) error {
	for key, child := range doc {
		childPath := path + "/" + escapeTofuPointerToken(key)

		if p.maskDuplicateAt(child, childPath) {
			doc[key] = newTofuMarker(childPath)
			p.seen[childPath] = true

			continue
		}

		if err := p.maskDuplicates(ctx, work, child, childPath); err != nil {
			return err
		}
	}

	return nil
}

// maskDuplicateList masks each duplicating element of list.
func (p *duplicatePass) maskDuplicateList(ctx context.Context, work *maskWork, list []any, path string) error {
	for i, child := range list {
		childPath := path + "/" + strconv.Itoa(i)

		if p.maskDuplicateAt(child, childPath) {
			list[i] = newTofuMarker(childPath)
			p.seen[childPath] = true

			continue
		}

		if err := p.maskDuplicates(ctx, work, child, childPath); err != nil {
			return err
		}
	}

	return nil
}

// maskAllLeaves replaces each leaf value under v with a marker for its path,
// and appends each marker path to masked. Containers keep their shape. A value
// at a route of skip already holds its marker, so the walk leaves it as it is
// and no key below it reaches a marker path. A nil skip skips nothing.
func maskAllLeaves(v any, base string, masked *[]string, skip *routeNode) any {
	if skip != nil && skip.applied {
		return v
	}

	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, elem := range typed {
			out[key] = maskAllLeaves(elem, base+"/"+escapeTofuPointerToken(key), masked, skip.child(key))
		}

		return out
	case []any:
		out := make([]any, len(typed))
		for i, elem := range typed {
			out[i] = maskAllLeaves(elem, base+"/"+strconv.Itoa(i), masked, skip.child(strconv.Itoa(i)))
		}

		return out
	default:
		*masked = append(*masked, base)

		return newTofuMarker(base)
	}
}

// child returns the node of token below n, or nil. A nil node has no child.
func (n *routeNode) child(token string) *routeNode {
	if n == nil {
		return nil
	}

	return n.children[token]
}

// maskUnmarkedInstance masks one instance with no kept marks for its version:
// each path of sensitive_attributes answers as one marker, and every other
// attribute value answers as a marker of its own. No key below a path of
// sensitive_attributes reaches a marker path, as the whole value is secret.
// The pointers spend from the budget of work as the pointers of a marked
// instance do.
func maskUnmarkedInstance(
	ctx context.Context, work *maskWork, instance map[string]any, attributes any, base string,
) (any, []string, error) {
	var masked []string

	var secrets []any

	applied := &routeSet{root: routeNode{applied: false, children: nil}}
	out := maskCollectors{seen: map[string]bool{}, masked: &masked, secrets: &secrets, applied: applied}

	// Only sensitive_attributes names a pointer here: there are no kept marks.
	pointers := tofuSensitivePointers(instance, "", "", nil)
	if err := maskPointers(ctx, work, attributes, pointerList{base: base, pointers: pointers}, &out); err != nil {
		return nil, nil, err
	}

	leaves := maskAllLeaves(attributes, base, &masked, &applied.root)
	if masked == nil {
		masked = []string{}
	}

	return leaves, masked, nil
}

// maskCollectors carries the collectors of maskTofuInstance across one
// pointer: the full paths already masked, each marker path, each masked
// secret for the duplicate pass, and the physical route of each pointer
// that masked something.
type maskCollectors struct {
	seen    map[string]bool
	masked  *[]string
	secrets *[]any
	applied *routeSet
}

// pointerName is one pointer of a mark: the pointer relative to the attributes
// and the full value path that its marker records.
type pointerName struct {
	relative string
	full     string
}

// pointerList is the pointers of one instance with the value path that they
// hang below.
type pointerList struct {
	base     string
	pointers []string
}

// maskOnePointer masks the relative pointer under attributes with a marker
// for full: it records full in the collectors, the masked secret for the
// duplicate pass, and the physical route. The pointer resolves once: the
// lookup of the secret and the mask follow the physical route, with no second
// resolution. A pointer below an already applied route masks nothing. A
// pointer at the same node is masked again.
func maskOnePointer(work *maskWork, attributes any, name pointerName, out *maskCollectors) error {
	relative, full := name.relative, name.full

	// An empty pointer names the whole value in a JSON Pointer, and a mark
	// that names the whole attributes has no route that a marker can replace
	// one by one. The read refuses it instead of masking a member with the
	// key "". Defense in depth: the reveal does not rely on this check, and
	// this check does not rely on a check of the source of the mark.
	if relative == "" {
		return &stateBoundError{cause: causeMarkNeedsGuess}
	}

	resolved, err := routeTokens(work, attributes, splitPointer(relative))
	if err != nil {
		return err
	}

	if !resolved.resolved {
		return nil
	}

	route := resolved.route

	// The attributes themselves are a wrapper that the pointer could not
	// resolve. No route can name the attributes, so a marker cannot replace
	// them, and the read refuses the state instead of answering a value that a
	// mark may name.
	if resolved.fellBack && len(route) == 0 {
		return &stateBoundError{cause: causeMarkNeedsGuess}
	}

	below, steps := out.applied.below(route)
	work.probe.routeSteps += steps

	if below {
		return nil
	}

	original, found := lookupRoute(attributes, route)

	if !maskRoute(attributes, route, full) {
		return nil
	}

	out.seen[full] = true
	*out.masked = append(*out.masked, full)

	out.applied.add(route)

	if found && propagableSecret(original) {
		*out.secrets = append(*out.secrets, original)
	}

	return nil
}

// instanceSite names one instance of a state: the position of its resource,
// its position in the resource, and its address.
type instanceSite struct {
	resource int
	position int
	address  string
}

// maskTofuInstance returns the masked attributes of one instance at position
// of the resource at resource index in the state: each path that
// sensitive_attributes or the kept marks name answers as a marker with its
// value path. A value that duplicates a masked secret answers masked too,
// so a derived copy no mark names still reads as a marker. With no kept
// marks, every attribute value answers as a marker. The second result holds
// each marker path, without duplicates. A pointer below an already masked
// pointer masks nothing. A pointer at the same node is masked again.
//
// The mark pass charges each pointer and each resolved token to the budget of
// work, which the whole read shares: instances that share base marks spend
// from one bound. It checks the context at the start and at each pointer, so
// a state with many pointers ends with ErrStateBound or with the end of the
// context.
func maskTofuInstance(
	ctx context.Context, work *maskWork, instance map[string]any, site instanceSite, marks SensitiveMarks,
) (any, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("mask instance: %w", err)
	}

	resource, position, address := site.resource, site.position, site.address
	base := tofuAttributesBase(resource, position)

	attributes := instance["attributes"]
	if attributes == nil {
		attributes = map[string]any{}
	}

	if len(marks) == 0 {
		return maskUnmarkedInstance(ctx, work, instance, attributes, base)
	}

	seen := map[string]bool{}

	var masked []string

	var secrets []any

	applied := &routeSet{root: routeNode{applied: false, children: nil}}
	out := maskCollectors{seen: seen, masked: &masked, secrets: &secrets, applied: applied}

	pointers := tofuSensitivePointers(instance, address, tofuInstanceBase(address), marks)
	if err := maskPointers(ctx, work, attributes, pointerList{base: base, pointers: pointers}, &out); err != nil {
		return nil, nil, err
	}

	if len(secrets) > 0 {
		pass := duplicatePass{index: newSecretIndex(work, secrets), seen: seen, masked: &masked}

		if err := pass.maskDuplicates(ctx, work, attributes, base); err != nil {
			return nil, nil, err
		}
	}

	if masked == nil {
		masked = []string{}
	}

	return attributes, masked, nil
}

// maskPointers masks each relative pointer under attributes. Each pointer
// costs its path and the fixed cost of a marker, as a value of the scan does:
// the scan of the values cannot see a pointer that names no value, so the
// pointers have a charge of their own. It checks the context at each pointer.
func maskPointers(ctx context.Context, work *maskWork, attributes any, list pointerList, out *maskCollectors) error {
	base, pointers := list.base, list.pointers

	for _, relative := range pointers {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("mask pointers: %w", err)
		}

		if err := work.budget.charge(len(base) + len(relative) + maskValueCost); err != nil {
			return err
		}

		work.probe.pointers++

		full := base + relative
		if out.seen[full] {
			continue
		}

		if err := maskOnePointer(work, attributes, pointerName{relative: relative, full: full}, out); err != nil {
			return err
		}
	}

	return nil
}

// tofuInstanceBase strips one trailing instance index from an address, so a
// kept mark for the resource base still matches an indexed instance.
func tofuInstanceBase(address string) string {
	open := strings.LastIndex(address, "[")
	if open < 0 || !strings.HasSuffix(address, "]") {
		return address
	}

	return address[:open]
}

// findTofuResource returns the position and the object of the resource with
// address, or ErrResourceNotFound. The address matches verbatim: the
// resource base for a single instance, or one instance address.
func findTofuResource(doc any, address string) (int, map[string]any, error) {
	entries, _ := tofuStateResources(doc)

	for _, entry := range entries {
		base := tofuResourceBase(entry.obj)
		if base == address {
			return entry.index, entry.obj, nil
		}

		for _, instance := range tofuInstances(entry.obj) {
			if tofuInstanceAddress(entry.obj, instance) == address {
				return entry.index, entry.obj, nil
			}
		}
	}

	return 0, nil, fmt.Errorf("%w: %q", ErrResourceNotFound, address)
}

// ReadStateResource returns one resource of state with its instances masked.
// Missing attributes read as an empty object.
func ReadStateResource(
	ctx context.Context, state []byte, marks SensitiveMarks, address string,
) (StateDetail, error) {
	doc, err := decodeBoundedState(ctx, state)
	if err != nil {
		return StateDetail{}, err
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return StateDetail{}, fmt.Errorf("read resource: %w", ctxErr)
	}

	position, obj, err := findTofuResource(doc, address)
	if err != nil {
		return StateDetail{}, err
	}

	if shapeErr := checkTofuInstanceShapes(obj, marks); shapeErr != nil {
		return StateDetail{}, shapeErr
	}

	base := tofuResourceBase(obj)

	detail := StateDetail{
		Address:   base,
		Type:      tofuField(obj, "type"),
		Provider:  tofuField(obj, "provider"),
		Module:    tofuField(obj, "module"),
		Instances: []StateInstance{},
		Masked:    []string{},
	}

	instances := tofuInstances(obj)

	// One work object covers the whole read: the scan of every instance and the
	// walk of every instance spend from one budget, and the scan of all
	// instances ends before the walk builds the first marker. Instances that
	// share base marks cannot spend the bound again for each instance.
	work := newMaskWork(nil)

	for i, instance := range instances {
		if err := checkInstanceWork(ctx, work, instance, position, i); err != nil {
			return StateDetail{}, err
		}
	}

	for i, instance := range instances {
		site := instanceSite{resource: position, position: i, address: tofuInstanceAddress(obj, instance)}

		attributes, masked, maskErr := maskTofuInstance(ctx, work, instance, site, marks)
		if maskErr != nil {
			return StateDetail{}, fmt.Errorf("mask instance %d: %w", i, maskErr)
		}

		detail.Instances = append(detail.Instances, StateInstance{Attributes: attributes})
		detail.Masked = append(detail.Masked, masked...)
	}

	if detail.Masked == nil {
		detail.Masked = []string{}
	}

	if err := ctx.Err(); err != nil {
		return StateDetail{}, fmt.Errorf("read resource: %w", err)
	}

	return detail, nil
}

// showModule is one module of the json-state rendering: its resources and
// its child modules.
type showModule struct {
	Resources    []showResource `json:"resources"`
	ChildModules []showModule   `json:"child_modules"` //nolint:tagliatelle // The OpenTofu wire name; it must not change.
}

// showResource is one resource instance of the json-state rendering with its
// values and the matching sensitive marks.
type showResource struct {
	Address         string `json:"address"`
	Values          any    `json:"values"`
	SensitiveValues any    `json:"sensitive_values"` //nolint:tagliatelle // The OpenTofu wire name; it must not change.
}

// collectShowResources appends every resource of module and its children, in
// document order.
func collectShowResources(module showModule, out *[]showResource) {
	*out = append(*out, module.Resources...)

	for _, child := range module.ChildModules {
		collectShowResources(child, out)
	}
}

// sensitiveLeaves appends the relative JSON Pointers of the values that
// sensitive marks: each true leaf of sensitive with the matching shape of
// values. Map keys escape per RFC 6901; array indices stay decimal.
func sensitiveLeaves(values, sensitive any, base string, out *[]string) {
	if flag, ok := sensitive.(bool); ok {
		if flag {
			*out = append(*out, base)
		}

		return
	}

	sensitiveMapLeaves(values, sensitive, base, out)
	sensitiveListLeaves(values, sensitive, base, out)
}

// sensitiveMapLeaves appends the marked paths of two objects: each key the
// sensitive object names.
func sensitiveMapLeaves(values, sensitive any, base string, out *[]string) {
	valuesMap, valuesOK := values.(map[string]any)
	sensitiveMap, sensitiveOK := sensitive.(map[string]any)

	if !valuesOK || !sensitiveOK {
		return
	}

	for key, marked := range sensitiveMap {
		sensitiveLeaves(valuesMap[key], marked, base+"/"+escapeTofuPointerToken(key), out)
	}
}

// sensitiveListLeaves appends the marked paths of two arrays: each index the
// sensitive array names within the values array.
func sensitiveListLeaves(values, sensitive any, base string, out *[]string) {
	valuesList, valuesOK := values.([]any)
	sensitiveList, sensitiveOK := sensitive.([]any)

	if !valuesOK || !sensitiveOK {
		return
	}

	for i := range sensitiveList {
		if i >= len(valuesList) {
			break
		}

		sensitiveLeaves(valuesList[i], sensitiveList[i], base+"/"+strconv.Itoa(i), out)
	}
}

// showValues is the values object of the json-state rendering: the root
// module the resources hang under.
type showValues struct {
	RootModule showModule `json:"root_module"` //nolint:tagliatelle // The OpenTofu wire name; it must not change.
}

// showDocument is the json-state rendering of a state version: only the
// values carry marks, so only they are decoded.
type showDocument struct {
	Values showValues `json:"values"`
}

// ExtractSensitiveMarks reads the paths that sensitive_values marks in the
// json-state rendering of a state version, by resource instance address. It
// keeps only the paths and never a value. A rendering without values reads
// as no marks: the read then masks every attribute value.
func ExtractSensitiveMarks(rendering []byte) (SensitiveMarks, error) {
	var doc showDocument

	dec := json.NewDecoder(bytes.NewReader(rendering))
	dec.UseNumber()

	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode json-state: %w", err)
	}

	var resources []showResource

	collectShowResources(doc.Values.RootModule, &resources)

	marks := SensitiveMarks{}

	for _, resource := range resources {
		if resource.Address == "" || resource.SensitiveValues == nil {
			continue
		}

		var paths []string

		sensitiveLeaves(resource.Values, resource.SensitiveValues, "", &paths)

		if len(paths) > 0 {
			marks[resource.Address] = append(marks[resource.Address], paths...)
		}
	}

	return marks, nil
}

// isTofuMarker reports whether v is a secret marker of a masked copy: an
// object with the secret flag set. The diff compares plain values with their
// masked copies side by side, so a marker on either side marks the path
// sensitive.
func isTofuMarker(v any) bool {
	marker, ok := v.(map[string]any)
	if !ok {
		return false
	}

	secret, ok := marker[markerSecretKey].(bool)

	return ok && secret
}

// tofuMaskedChild returns the child of masked under key, or nil when masked
// is no object or holds no such key.
func tofuMaskedChild(masked any, key string) any {
	obj, ok := masked.(map[string]any)
	if !ok {
		return nil
	}

	return obj[key]
}

// tofuMaskedAt returns the element of masked at index, or nil when masked is
// no array or holds no such element.
func tofuMaskedAt(masked any, index int) any {
	list, ok := masked.([]any)
	if !ok || index < 0 || index >= len(list) {
		return nil
	}

	return list[index]
}

// tofuDiffer compares plain state values with their masked copies side by
// side. It appends the resource-relative paths that differ: plain changes to
// paths, and changes with a marker on either masked side to secrets.
type tofuDiffer struct {
	paths   *[]string
	secrets *[]string
}

// secret handles a value pair where either masked side is a marker: equal
// plain values are no change, different ones are one entry in secrets. It
// reports whether it handled the pair.
func (d *tofuDiffer) secret(from, to, fromMasked, toMasked any, base string) bool {
	if !isTofuMarker(fromMasked) && !isTofuMarker(toMasked) {
		return false
	}

	if reflect.DeepEqual(from, to) {
		return true
	}

	*d.secrets = append(*d.secrets, base)

	return true
}

// single handles a value pair where a key lives on one side only: one entry
// for the key, in secrets when the present masked side marks it, else in
// paths. It never recurses into the added or removed value, so no nested
// value of it ever answers.
func (d *tofuDiffer) single(fromMasked, toMasked any, child string) {
	if isTofuMarker(fromMasked) || isTofuMarker(toMasked) {
		*d.secrets = append(*d.secrets, child)
	} else {
		*d.paths = append(*d.paths, child)
	}
}

// maps appends the child paths under base that differ between two objects.
func (d *tofuDiffer) maps(from, to map[string]any, fromMasked, toMasked any, base string) {
	for _, key := range tofuSortedKeys(from, to) {
		child := base + "/" + escapeTofuPointerToken(key)
		valFrom, inFrom := from[key]
		valTo, inTo := to[key]

		if !inFrom || !inTo {
			d.single(tofuMaskedChild(fromMasked, key), tofuMaskedChild(toMasked, key), child)

			continue
		}

		d.values(valFrom, valTo, tofuMaskedChild(fromMasked, key), tofuMaskedChild(toMasked, key), child)
	}
}

// tofuSortedKeys returns the sorted union of the keys of two objects.
func tofuSortedKeys(from, to map[string]any) []string {
	seen := map[string]bool{}
	for key := range from {
		seen[key] = true
	}

	for key := range to {
		seen[key] = true
	}

	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}

	slices.Sort(keys)

	return keys
}

// lists appends the child paths under base that differ between two arrays: a
// length change is one entry for the array itself, in secrets when either
// masked side marks the array.
func (d *tofuDiffer) lists(from, to []any, fromMasked, toMasked any, base string) {
	if len(from) != len(to) {
		d.single(fromMasked, toMasked, base)

		return
	}

	for i := range from {
		child := base + "/" + strconv.Itoa(i)
		d.values(from[i], to[i], tofuMaskedAt(fromMasked, i), tofuMaskedAt(toMasked, i), child)
	}
}

// unwrapped handles two dynamic values the CLI stores wrapped with their
// type: they compare transparently on their value, so a mark below such an
// object names the unwrapped path. It reports whether both sides wrapped.
func (d *tofuDiffer) unwrapped(from, to, fromMasked, toMasked any, base string) bool {
	fromWrapped, ok := from.(map[string]any)
	if !ok || !isDynamicWrapper(fromWrapped) {
		return false
	}

	toWrapped, ok := to.(map[string]any)
	if !ok || !isDynamicWrapper(toWrapped) {
		return false
	}

	d.values(fromWrapped["value"], toWrapped["value"], tofuValueMask(fromMasked), tofuValueMask(toMasked), base)

	return true
}

// tofuValueMask returns the mask of the value inside a wrapped dynamic mask,
// or nil when the mask is no wrapper.
func tofuValueMask(masked any) any {
	wrapped, ok := masked.(map[string]any)
	if !ok || isTofuMarker(masked) {
		return nil
	}

	return wrapped["value"]
}

// shaped compares two values of the same container shape: two objects or two
// arrays. It reports whether both sides shared a shape.
func (d *tofuDiffer) shaped(from, to, fromMasked, toMasked any, base string) bool {
	if fromMap, ok := from.(map[string]any); ok {
		if toMap, ok := to.(map[string]any); ok {
			d.maps(fromMap, toMap, fromMasked, toMasked, base)

			return true
		}
	}

	if fromList, ok := from.([]any); ok {
		if toList, ok := to.([]any); ok {
			d.lists(fromList, toList, fromMasked, toMasked, base)

			return true
		}
	}

	return false
}

// values appends the resource-relative paths under base that differ between
// from and to. A marker on either masked side compares the plain values:
// equal values are no change, different ones are one entry in secrets, never
// in paths and never a value.
func (d *tofuDiffer) values(from, to, fromMasked, toMasked any, base string) {
	if d.secret(from, to, fromMasked, toMasked, base) {
		return
	}

	if d.unwrapped(from, to, fromMasked, toMasked, base) {
		return
	}

	if d.shaped(from, to, fromMasked, toMasked, base) {
		return
	}

	if !reflect.DeepEqual(from, to) {
		*d.paths = append(*d.paths, base)
	}
}

// tofuDiffResource holds the changed paths and secret paths of one resource
// present in both versions.
type tofuDiffResource struct {
	paths   []string
	secrets []string
}

// maskedInstanceCopy returns the masked attributes of one instance without
// touching the decoded state: it masks a copy, so the diff still compares
// the plain values. Position and resource name the value paths of the
// markers. With no kept marks for the version every attribute value answers
// as a marker.
func maskedInstanceCopy(
	ctx context.Context, work *maskWork, instance map[string]any, site instanceSite, marks SensitiveMarks,
) (any, error) {
	copied, err := json.Marshal(instance)
	if err != nil {
		return nil, fmt.Errorf("copy instance %s: %w", site.address, err)
	}

	var fresh map[string]any

	dec := json.NewDecoder(bytes.NewReader(copied))
	dec.UseNumber()

	if decodeErr := dec.Decode(&fresh); decodeErr != nil {
		return nil, fmt.Errorf("copy instance %s: %w", site.address, decodeErr)
	}

	masked, _, err := maskTofuInstance(ctx, work, fresh, site, marks)
	if err != nil {
		return nil, err
	}

	return masked, nil
}

// tofuDiffSide is one side of an instance diff: the sorted instances with
// their addresses and their masked attribute copies.
type tofuDiffSide struct {
	instances []map[string]any
	addrs     []string
	masked    []any
}

// tofuInstanceAttrs returns the attributes of an instance, or an empty object
// when the instance holds none. Attributes are always objects in the state
// file; anything else reads as empty, so the diff still answers.
func tofuInstanceAttrs(instance map[string]any) any {
	attrs, ok := instance["attributes"].(map[string]any)
	if !ok || attrs == nil {
		return map[string]any{}
	}

	return attrs
}

// diffSingleInstance returns the changed paths of one instance on each side:
// the attributes compare under "/attributes".
func diffSingleInstance(from, to tofuDiffSide) tofuDiffResource {
	out := tofuDiffResource{paths: []string{}, secrets: []string{}}
	differ := tofuDiffer{paths: &out.paths, secrets: &out.secrets}

	var fromMasked, toMasked any

	if len(from.masked) == 1 {
		fromMasked = from.masked[0]
	}

	if len(to.masked) == 1 {
		toMasked = to.masked[0]
	}

	differ.values(
		tofuInstanceAttrs(from.instances[0]), tofuInstanceAttrs(to.instances[0]),
		fromMasked, toMasked, "/attributes",
	)

	slices.Sort(out.paths)
	slices.Sort(out.secrets)

	return out
}

// diffMultiInstance returns the changed paths of several instances on each
// side: each pair compares under "/instances/<position>/attributes" in
// address order. A differing address set is one entry for "/instances".
func diffMultiInstance(from, to tofuDiffSide) tofuDiffResource {
	out := tofuDiffResource{paths: []string{}, secrets: []string{}}

	for i := range from.instances {
		if from.addrs[i] != to.addrs[i] {
			out.paths = append(out.paths, "/instances")

			return out
		}
	}

	differ := tofuDiffer{paths: &out.paths, secrets: &out.secrets}

	for i := range from.instances {
		var fromMasked, toMasked any

		if i < len(from.masked) {
			fromMasked = from.masked[i]
		}

		if i < len(to.masked) {
			toMasked = to.masked[i]
		}

		base := "/instances/" + strconv.Itoa(i) + "/attributes"
		fromAttrs := tofuInstanceAttrs(from.instances[i])
		toAttrs := tofuInstanceAttrs(to.instances[i])
		differ.values(fromAttrs, toAttrs, fromMasked, toMasked, base)
	}

	slices.Sort(out.paths)
	slices.Sort(out.secrets)

	return out
}

// diffTofuInstances returns the changed paths of the instances of one
// resource present in both versions. Instances match by address: with one
// instance on each side the attributes compare under "/attributes". With
// several, each pair compares under "/instances/<position>/attributes" in
// address order. A differing instance set is one entry for "/instances".
func diffTofuInstances(from, to tofuDiffSide) tofuDiffResource {
	if len(from.instances) != len(to.instances) {
		return tofuDiffResource{paths: []string{"/instances"}, secrets: []string{}}
	}

	if len(from.instances) == 1 {
		return diffSingleInstance(from, to)
	}

	return diffMultiInstance(from, to)
}

// sortTofuInstances orders instances by address, returning the instances with
// their addresses in that order.
func sortTofuInstances(obj map[string]any, instances []map[string]any) ([]map[string]any, []string) {
	type addressed struct {
		address  string
		instance map[string]any
	}

	ordered := make([]addressed, 0, len(instances))

	for _, instance := range instances {
		ordered = append(ordered, addressed{address: tofuInstanceAddress(obj, instance), instance: instance})
	}

	slices.SortFunc(ordered, func(a, b addressed) int {
		return strings.Compare(a.address, b.address)
	})

	sorted := make([]map[string]any, 0, len(ordered))
	addrs := make([]string, 0, len(ordered))

	for _, entry := range ordered {
		sorted = append(sorted, entry.instance)
		addrs = append(addrs, entry.address)
	}

	return sorted, addrs
}

// tofuResourceSide is one side of a resource diff: the resource object with
// its kept marks and its position in its own state.
type tofuResourceSide struct {
	obj   map[string]any
	marks SensitiveMarks
	index int
}

// tofuResourcePair is one resource present in both versions.
type tofuResourcePair struct {
	from tofuResourceSide
	to   tofuResourceSide
}

// maskSide returns the sorted instances of side with their addresses and
// their masked attribute copies.
func maskSide(ctx context.Context, work *maskWork, side tofuResourceSide) (tofuDiffSide, error) {
	instances := tofuInstances(side.obj)
	sorted, addrs := sortTofuInstances(side.obj, instances)

	masked := make([]any, 0, len(sorted))

	for i, instance := range sorted {
		copied, err := maskedInstanceCopy(
			ctx, work, instance, instanceSite{resource: side.index, position: i, address: addrs[i]}, side.marks,
		)
		if err != nil {
			return tofuDiffSide{}, err
		}

		masked = append(masked, copied)
	}

	return tofuDiffSide{instances: sorted, addrs: addrs, masked: masked}, nil
}

// diffTofuResource returns the changed paths and secret paths of one
// resource present in both versions. The identity fields (type, provider,
// module, mode) compare as plain paths; the instances compare with their
// masked copies side by side, so a sensitive change lands in secrets. The
// result holds empty slices, never nil, when nothing changed.
func diffTofuResource(ctx context.Context, work *maskWork, pair tofuResourcePair) (tofuDiffResource, error) {
	out := tofuDiffResource{paths: []string{}, secrets: []string{}}

	for _, field := range []string{"type", "provider", "module", "mode"} {
		if tofuField(pair.from.obj, field) != tofuField(pair.to.obj, field) {
			out.paths = append(out.paths, "/"+field)
		}
	}

	fromSide, err := maskSide(ctx, work, pair.from)
	if err != nil {
		return tofuDiffResource{}, err
	}

	toSide, err := maskSide(ctx, work, pair.to)
	if err != nil {
		return tofuDiffResource{}, err
	}

	entry := diffTofuInstances(fromSide, toSide)
	out.paths = append(out.paths, entry.paths...)
	out.secrets = append(out.secrets, entry.secrets...)

	slices.Sort(out.paths)
	slices.Sort(out.secrets)

	return out, nil
}

// tofuResourcesByBase maps each resource base of entries to its object. Later
// entries with the same base win, as each base names one resource.
func tofuResourcesByBase(entries []tofuResourceEntry) map[string]map[string]any {
	out := make(map[string]map[string]any, len(entries))
	for _, entry := range entries {
		out[tofuResourceBase(entry.obj)] = entry.obj
	}

	return out
}

// tofuResourceIndex maps each resource base of entries to its position in the
// state, so masked copies name the value paths of their own version.
func tofuResourceIndex(entries []tofuResourceEntry) map[string]int {
	out := make(map[string]int, len(entries))
	for _, entry := range entries {
		out[tofuResourceBase(entry.obj)] = entry.index
	}

	return out
}

// tofuDiffMismatch holds the sorted diff entries of two states before paging,
// with the count of skipped entries the server could not read.
type tofuDiffMismatch struct {
	added     []string
	removed   []string
	changed   []StateDiffChanged
	differing []string
	skipped   int
}

// tofuVersionSide is one state of a diff: its resources by base address with
// their positions, and its kept marks.
type tofuVersionSide struct {
	byBase map[string]map[string]any
	index  map[string]int
	marks  SensitiveMarks
}

// collectTofuDiff compares the resources by base address: added holds the
// addresses only in to, removed those only in from, and changed those in
// both with a change. Differing holds the sorted addresses that differ in
// any way.
func collectTofuDiff(ctx context.Context, work *maskWork, from, to tofuVersionSide) (tofuDiffMismatch, error) {
	var out tofuDiffMismatch

	for address := range to.byBase {
		if _, ok := from.byBase[address]; !ok {
			out.added = append(out.added, address)
			out.differing = append(out.differing, address)
		}
	}

	for address := range from.byBase {
		if _, ok := to.byBase[address]; !ok {
			out.removed = append(out.removed, address)
			out.differing = append(out.differing, address)
		}
	}

	for address, fromObj := range from.byBase {
		toObj, ok := to.byBase[address]
		if !ok {
			continue
		}

		pair := tofuResourcePair{
			from: tofuResourceSide{obj: fromObj, marks: from.marks, index: from.index[address]},
			to:   tofuResourceSide{obj: toObj, marks: to.marks, index: to.index[address]},
		}

		entry, err := diffTofuResource(ctx, work, pair)
		if err != nil {
			return tofuDiffMismatch{}, err
		}

		if len(entry.paths) == 0 && len(entry.secrets) == 0 {
			continue
		}

		out.changed = append(
			out.changed,
			StateDiffChanged{Address: address, ChangedPaths: entry.paths, ChangedSecrets: entry.secrets},
		)
		out.differing = append(out.differing, address)
	}

	slices.Sort(out.added)
	slices.Sort(out.removed)
	slices.SortFunc(out.changed, func(a, b StateDiffChanged) int {
		return strings.Compare(a.Address, b.Address)
	})
	slices.Sort(out.differing)

	return out, nil
}

// pageTofuDiff returns the page of mismatch at offset with at most limit
// differing addresses.
func pageTofuDiff(mismatch tofuDiffMismatch, offset, limit int) StateDiff {
	page := StateDiff{
		Added:      []string{},
		Removed:    []string{},
		Changed:    []StateDiffChanged{},
		NextCursor: "",
		Incomplete: mismatch.skipped > 0,
	}

	if offset >= len(mismatch.differing) {
		return page
	}

	end := min(offset+limit, len(mismatch.differing))
	window := map[string]bool{}

	for _, address := range mismatch.differing[offset:end] {
		window[address] = true
	}

	for _, address := range mismatch.added {
		if window[address] {
			page.Added = append(page.Added, address)
		}
	}

	for _, address := range mismatch.removed {
		if window[address] {
			page.Removed = append(page.Removed, address)
		}
	}

	for _, entry := range mismatch.changed {
		if window[entry.Address] {
			page.Changed = append(page.Changed, entry)
		}
	}

	if end < len(mismatch.differing) {
		page.NextCursor = strconv.Itoa(end)
		page.Incomplete = true
	}

	return page
}

// StateWithMarks is one side of a diff: the plain state with the kept
// sensitive marks of its version. A version with no kept marks masks every
// attribute value, so any change then lands in changed secrets.
type StateWithMarks struct {
	State []byte
	Marks SensitiveMarks
}

// emptyTofuDiff returns an empty diff that still reads cut short.
func emptyTofuDiff() StateDiff {
	return StateDiff{
		Added:      []string{},
		Removed:    []string{},
		Changed:    []StateDiffChanged{},
		NextCursor: "",
		Incomplete: true,
	}
}

// tofuVersionSideOf reads one side of a diff: its resources by base address
// with their positions, and its kept marks.
func tofuVersionSideOf(entries []tofuResourceEntry, marks SensitiveMarks) tofuVersionSide {
	return tofuVersionSide{
		byBase: tofuResourcesByBase(entries),
		index:  tofuResourceIndex(entries),
		marks:  marks,
	}
}

// checkEntriesWork runs checkInstanceWork over every instance of each side
// with the budget of work. The diff passes the same work object on to the
// walk, so the bound covers the scan and the walk of both sides.
func checkEntriesWork(ctx context.Context, work *maskWork, sides ...[]tofuResourceEntry) error {
	for _, entries := range sides {
		for _, entry := range entries {
			for i, instance := range tofuInstances(entry.obj) {
				if err := checkInstanceWork(ctx, work, instance, entry.index, i); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

// walkTofuDiff scans and walks both sides of a diff with one work object, so
// one budget covers the whole diff. It fails when the context ends at any
// point, also after the last check of the walk.
func walkTofuDiff(
	ctx context.Context, from, to tofuVersionSide, entries [2][]tofuResourceEntry,
) (tofuDiffMismatch, error) {
	var none tofuDiffMismatch

	work := newMaskWork(nil)

	if workErr := checkEntriesWork(ctx, work, entries[0], entries[1]); workErr != nil {
		return none, workErr
	}

	mismatch, err := collectTofuDiff(ctx, work, from, to)
	if err != nil {
		return none, fmt.Errorf("diff states: %w", err)
	}

	// Defense in depth: the walk checks the context at each instance and each
	// pointer too. This check stays so that a context that ends after the last
	// of those checks never gives a diff.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return none, fmt.Errorf("diff states: %w", ctxErr)
	}

	return mismatch, nil
}

// DiffStates returns the diff of two states: from is the older side, to is
// the newer one. Added holds the sorted addresses only in to, Removed the
// sorted addresses only in from, and Changed the sorted resources in both
// with a change. No value leaves the diff: a changed, added or removed
// sensitive value is one path in ChangedSecrets. Cursor is "" or the
// NextCursor of an earlier page; size is the page size, or zero for the
// default page, and counts differing addresses. Resources match by base
// address across versions.
func DiffStates(ctx context.Context, from, to StateWithMarks, cursor string, size int) (StateDiff, error) {
	offset, err := tofuOffset(cursor)
	if err != nil {
		return StateDiff{}, err
	}

	limit, err := tofuLimit(size)
	if err != nil {
		return StateDiff{}, err
	}

	mismatch, readable, err := diffMismatch(ctx, from, to)
	if err != nil {
		return StateDiff{}, err
	}

	if !readable {
		return emptyTofuDiff(), nil
	}

	return pageTofuDiff(mismatch, offset, limit), nil
}

// diffMismatch decodes both sides and compares their resources. It checks the
// context after the decode and before the work scan, and the work scan before
// it builds any marker. The second result is false when a side holds no
// resources array that the server can read: the diff is then empty.
func diffMismatch(ctx context.Context, from, to StateWithMarks) (tofuDiffMismatch, bool, error) {
	var none tofuDiffMismatch

	fromDoc, err := decodeBoundedState(ctx, from.State)
	if err != nil {
		return none, false, err
	}

	toDoc, err := decodeBoundedState(ctx, to.State)
	if err != nil {
		return none, false, err
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return none, false, fmt.Errorf("diff states: %w", ctxErr)
	}

	fromEntries, fromSkipped := tofuStateResources(fromDoc)
	toEntries, toSkipped := tofuStateResources(toDoc)

	if (fromEntries == nil && fromSkipped) || (toEntries == nil && toSkipped) {
		return none, false, nil
	}

	mismatch, err := walkTofuDiff(
		ctx,
		tofuVersionSideOf(fromEntries, from.Marks),
		tofuVersionSideOf(toEntries, to.Marks),
		[2][]tofuResourceEntry{fromEntries, toEntries},
	)
	if err != nil {
		return none, false, err
	}

	if fromSkipped || toSkipped {
		mismatch.skipped = 1
	}

	return mismatch, true, nil
}
