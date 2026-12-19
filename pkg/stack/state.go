package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/ctxread"
)

// Masked state read for the console: a paged resource list, one resource
// and the stack outputs of a checkpoint. A read replaces each secret value
// with a marker that holds the value path and never the value (ADR 41).

const (
	// secretSigKey marks special values in a deployment: secrets, assets,
	// archives and resource references all carry it. It is the Pulumi
	// signature for special values.
	secretSigKey = "4dabf18193072939515e22adb298388d" //nolint:gosec // Well-known Pulumi signature key, not a credential.
	// secretSigValue marks a secret under the signature key: only an object
	// with this value is a secret, with any secrets provider. Assets,
	// archives and resource references carry other values under the same
	// key, and masking leaves them alone.
	secretSigValue = "1b47061264138c4ac30d75fd1eb44270"
	// stackResourceType is the type of the automatic stack resource. Its
	// outputs are the stack outputs, and a deployment with only this
	// resource holds no managed resources.
	stackResourceType = "pulumi:pulumi:Stack"
	// maxStateLimit bounds one page of the resource list.
	maxStateLimit = 500
)

// ErrResourceNotFound reports that a deployment holds no resource with the
// given URN.
var ErrResourceNotFound = errors.New("resource not found")

// StateResource is one entry of the masked resource list: the identity of
// the resource as stored, and whether it differs from the previous version
// or is new.
type StateResource struct {
	URN      string
	Type     string
	Provider string
	Parent   string
	Changed  bool
}

// StatePage is one page of the masked resource list. NextCursor names the
// cursor of the next page, or is empty when the page is the last one.
// Incomplete with a Reason says the server cut the list short of paging,
// for example when the deployment holds entries the server skips.
type StatePage struct {
	Resources  []StateResource
	NextCursor string
	Incomplete bool
	Reason     string
}

// StateDetail is one resource with its masked inputs and outputs. Masked
// holds the value path of each marker in Inputs and Outputs. It is
// authoritative: a real value with the shape of a marker but no entry in
// Masked is a real value.
type StateDetail struct {
	URN      string
	Type     string
	Provider string
	Parent   string
	Inputs   any
	Outputs  any
	Masked   []string
}

// StateOutputs are the masked outputs of the stack resource of one version.
type StateOutputs struct {
	Outputs any
	Masked  []string
}

// StateDiffChanged is one resource present in both versions with a change:
// the URN, the resource-relative value paths that changed
// (for example "/outputs/greeting" or "/type"), and the paths of secrets
// whose ciphertext changed. A secret value is never in the diff: a changed
// secret is one path in ChangedSecrets. Secrets compare as ciphertext, and
// the CLI may encrypt the same value again with a new nonce, so
// ChangedSecrets may name a secret whose value did not change. The server
// never decrypts for a diff.
type StateDiffChanged struct {
	URN            string
	ChangedPaths   []string
	ChangedSecrets []string
}

// StateDiff is the diff of two deployments: the sorted URNs added and
// removed, and the sorted changed resources with their paths. NextCursor
// names the cursor of the next page, or is empty when the page is the last
// one. Incomplete with a Reason says the server cut the list short of
// paging, for example when a deployment holds entries the server skips.
type StateDiff struct {
	Added      []string
	Removed    []string
	Changed    []StateDiffChanged
	NextCursor string
	Incomplete bool
	Reason     string
}

// EscapePointerToken escapes one JSON Pointer token (RFC 6901): `~` first,
// then `/`.
func EscapePointerToken(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// isSecret reports whether v is a secret value: an object whose signature
// key holds the secret value. The value is the same with every secrets
// provider, so the check works with each one. Assets, archives and resource
// references share the key with other values and are not secrets.
func isSecret(v any) bool {
	obj, ok := v.(map[string]any)
	if !ok {
		return false
	}

	text, ok := obj[secretSigKey].(string)

	return ok && secretSignature(text)
}

// secretSignature reports whether text, the value under the signature key,
// marks a secret. The masked read and the reveal lookup both decide with it.
func secretSignature(text string) bool {
	return text == secretSigValue
}

// maskValue copies v with each secret replaced by a marker for base, and
// appends each marker path to masked. Map keys escape per RFC 6901;
// array indices stay decimal.
func maskValue(v any, base string, masked *[]string) any {
	if isSecret(v) {
		*masked = append(*masked, base)

		return map[string]any{"secret": true, "path": base}
	}

	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, elem := range typed {
			out[key] = maskValue(elem, base+"/"+EscapePointerToken(key), masked)
		}

		return out
	case []any:
		out := make([]any, len(typed))
		for i, elem := range typed {
			out[i] = maskValue(elem, base+"/"+strconv.Itoa(i), masked)
		}

		return out
	default:
		return v
	}
}

// normalizeValue copies v with each secret replaced by one fixed marker, so
// two resources compare equal when only secret values differ.
func normalizeValue(v any) any {
	if isSecret(v) {
		return map[string]any{"secret": true}
	}

	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, elem := range typed {
			out[key] = normalizeValue(elem)
		}

		return out
	case []any:
		out := make([]any, len(typed))
		for i, elem := range typed {
			out[i] = normalizeValue(elem)
		}

		return out
	default:
		return v
	}
}

// decodeDeployment decodes deployment into a generic object with numbers
// kept exact. The decode reads the document through a reader that checks ctx
// once for each chunk, and checks ctx again before the depth walk, so a
// canceled request stops the decode. It returns an error that matches the
// error of ctx then.
func decodeDeployment(ctx context.Context, deployment []byte) (any, error) {
	dec := json.NewDecoder(ctxread.NewReader(ctx, bytes.NewReader(deployment)))
	dec.UseNumber()

	var doc any

	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode deployment: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("decode deployment: %w", err)
	}

	if !withinDepth(doc, 0) {
		return nil, fmt.Errorf("decode deployment: %w", ErrStateBound)
	}

	return doc, nil
}

// The names of the two value fields of a resource.
const (
	fieldInputs  = "inputs"
	fieldOutputs = "outputs"
)

// MaxStateDepth is the deepest nesting of a stored state that a masked read
// walks. Each marker path holds its whole prefix, so the memory of a read
// grows with the depth of each value. Real states nest far less. Both tools
// use this one number.
const MaxStateDepth = 100

// maxMaskWorkBytes bounds the work of one masked read: the total of the value
// paths that the read builds, plus a fixed cost for the marker of each value.
// A document under the version size cap can hold millions of small leaves,
// each with a long path, so the depth alone does not bound the work. The scan
// counts the work before the walk builds any path or marker. One read shares
// one budget across all the values that it walks, so the inputs and the
// outputs of a resource draw from the same limit.
const maxMaskWorkBytes = 128 << 20

// maskValueCost is the fixed work that a masked read charges for each value,
// a container or a leaf, on top of the bytes of its path. It stands for the
// marker and the copy that the walk allocates for the value.
const maskValueCost = 256

// maskBudget counts the work that the scan of one masked read has spent. A
// read makes one budget and passes it to each scan, so a second scan in the
// same read starts from what the first scan spent.
type maskBudget struct {
	spent int
}

// charge adds n bytes of work to the budget. It returns ErrStateBound when
// the budget is past maxMaskWorkBytes.
func (b *maskBudget) charge(n int) error {
	b.spent += n
	if b.spent > maxMaskWorkBytes {
		return ErrStateBound
	}

	return nil
}

// ErrStateBound reports a deployment that a masked read refuses because it
// nests deeper than MaxStateDepth, or because the paths and the markers of its
// values would cost more than maxMaskWorkBytes. The refusal builds no path, so
// a hostile document cannot exhaust the memory of the server.
var ErrStateBound = errors.New("state is too deep or too large for a masked read")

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

// checkMaskWork returns ErrStateBound when a masked read of v, whose own path
// has prefix bytes, would nest deeper than MaxStateDepth or would push budget
// past maxMaskWorkBytes. Each value costs the bytes of its path plus
// maskValueCost. It builds no path itself.
//
// Defense in depth: decodeDeployment checks the depth of the whole document
// with withinDepth before a masked read reaches this scan. This scan does not
// rely on that check. It stays so that a caller of the walk that did not call
// decodeDeployment cannot skip the depth bound, and it adds the work bound
// that withinDepth does not have.
func checkMaskWork(budget *maskBudget, v any, prefix int) error {
	return scanMaskWork(budget, v, prefix, 0)
}

// scanMaskWork charges the value v, then each value under it, to budget. The
// path of v has prefix bytes.
func scanMaskWork(budget *maskBudget, v any, prefix, depth int) error {
	if depth > MaxStateDepth {
		return ErrStateBound
	}

	if err := budget.charge(prefix + maskValueCost); err != nil {
		return err
	}

	switch typed := v.(type) {
	case map[string]any:
		for key, elem := range typed {
			length := prefix + 1 + len(key) + strings.Count(key, "~") + strings.Count(key, "/")

			if err := scanMaskWork(budget, elem, length, depth+1); err != nil {
				return err
			}
		}
	case []any:
		for i, elem := range typed {
			if err := scanMaskWork(budget, elem, prefix+1+len(strconv.Itoa(i)), depth+1); err != nil {
				return err
			}
		}
	default:
		// A scalar has no child.
	}

	return nil
}

// resourceField reads one string field of a resource, or "" when the field
// is missing or of another shape.
func resourceField(obj map[string]any, key string) string {
	text, ok := obj[key].(string)
	if !ok {
		return ""
	}

	return text
}

// resourceList reads the resources array of doc. Entries that are not
// objects with a string URN are skipped; the second result counts them.
func resourceList(doc any) ([]map[string]any, int) {
	top, ok := doc.(map[string]any)
	if !ok {
		return nil, 1
	}

	raw := top["resources"]
	if raw == nil {
		return nil, 0
	}

	list, ok := raw.([]any)
	if !ok {
		return nil, 1
	}

	var entries []map[string]any

	skipped := 0

	for _, elem := range list {
		obj, ok := elem.(map[string]any)
		if !ok {
			skipped++

			continue
		}

		if resourceField(obj, "urn") == "" {
			skipped++

			continue
		}

		entries = append(entries, obj)
	}

	return entries, skipped
}

// fingerprintOf returns the comparison shape of one resource: its identity
// fields (type, provider, parent) with normalized inputs and outputs.
// Other stored fields, for example protect or aliases, do not mark a
// resource changed; secrets compare by marker, so a new ciphertext alone
// still reads unchanged.
func fingerprintOf(obj map[string]any) string {
	shaped := map[string]any{
		"type":       resourceField(obj, "type"),
		"provider":   resourceField(obj, "provider"),
		"parent":     resourceField(obj, "parent"),
		fieldInputs:  normalizeValue(obj[fieldInputs]),
		fieldOutputs: normalizeValue(obj[fieldOutputs]),
	}

	raw, err := json.Marshal(shaped)
	if err != nil {
		return fmt.Sprintf("%v", shaped)
	}

	return string(raw)
}

// matchStateFilter reports whether a resource matches the list filter: an
// empty filter matches every resource, otherwise the filter is a substring
// of the URN or of the resource type. It never matches attribute values.
func matchStateFilter(urn, typ, filter string) bool {
	if filter == "" {
		return true
	}

	return strings.Contains(urn, filter) || strings.Contains(typ, filter)
}

// StateListQuery names one page of a resource list: Cursor is "" or the
// NextCursor of an earlier page, Limit is 1 to 500, and Filter is a substring
// of the URN or of the resource type, or "" for no filter.
type StateListQuery struct {
	Cursor string
	Limit  int
	Filter string
}

// ListResources returns the page q of the masked resource list of the
// deployment of c, with previous as the deployment of the previous version, as
// ListStateResources does.
func (c Checkpoint) ListResources(ctx context.Context, previous []byte, q StateListQuery) (StatePage, error) {
	return ListStateResources(ctx, c.Deployment, previous, q)
}

// ListStateResources returns the page q of the masked resource list of the
// current deployment. Previous is the deployment of the previous version,
// or nil when there is none: every resource then counts as new. Cursor is
// "" or the NextCursor of an earlier page; limit is 1 to 500. Filter is a
// substring of the URN or of the resource type, or "" for no filter: it
// never matches attribute values. Resources keep the order of the
// deployment; matching across versions uses the URN. Paging applies after
// the filter, so a page holds only matching resources.
//
// The list checks ctx in the decode of each document and once for each
// resource that it walks, so a canceled request stops the work. It returns an
// error that matches the error of ctx then.
func ListStateResources(ctx context.Context, current, previous []byte, q StateListQuery) (StatePage, error) {
	cursor, limit, filter := q.Cursor, q.Limit, q.Filter

	offset, err := stateOffset(cursor)
	if err != nil {
		return StatePage{}, err
	}

	if limit <= 0 || limit > maxStateLimit {
		return StatePage{}, fmt.Errorf("%w: resource limit %d, want 1 to %d", ErrInvalidUpdate, limit, maxStateLimit)
	}

	doc, err := decodeDeployment(ctx, current)
	if err != nil {
		return StatePage{}, err
	}

	entries, skipped := resourceList(doc)
	if entries == nil && skipped > 0 {
		return StatePage{
			Resources:  []StateResource{},
			NextCursor: "",
			Incomplete: true,
			Reason:     "the deployment holds no resources array",
		}, nil
	}

	marks, err := previousFingerprints(ctx, previous)
	if err != nil {
		return StatePage{}, err
	}

	summaries, err := stateSummaries(ctx, entries, marks, filter)
	if err != nil {
		return StatePage{}, err
	}

	page := StatePage{Resources: []StateResource{}, NextCursor: "", Incomplete: skipped > 0, Reason: ""}
	if skipped > 0 {
		page.Reason = "the deployment holds entries without a URN that the server skips"
	}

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

// stateSummaries returns the resource entries as summaries in deployment
// order, with only the entries that match the filter. Matching across
// versions uses the URN: a resource is new when marks holds no fingerprint
// for it, or when the fingerprint differs. It checks ctx before each entry
// and stops with the error of ctx when ctx has ended.
func stateSummaries(
	ctx context.Context, entries []map[string]any, marks map[string]string, filter string,
) ([]StateResource, error) {
	summaries := make([]StateResource, 0, len(entries))

	for _, obj := range entries {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("list resources: %w", err)
		}

		urn := resourceField(obj, "urn")
		typ := resourceField(obj, "type")

		if !matchStateFilter(urn, typ, filter) {
			continue
		}

		mark, ok := marks[urn]

		summaries = append(summaries, StateResource{
			URN:      urn,
			Type:     typ,
			Provider: resourceField(obj, "provider"),
			Parent:   resourceField(obj, "parent"),
			Changed:  !ok || mark != fingerprintOf(obj),
		})
	}

	return summaries, nil
}

// previousFingerprints maps each URN of previous to its fingerprint, or
// holds nothing when previous is nil, has no resources, or does not decode.
// A previous state that is past the bound of a masked read returns
// ErrStateBound, so the list answers the bound and does not list every
// resource as changed.
//
// It checks ctx in the decode and before each entry, and stops with the error
// of ctx when ctx has ended: a canceled read is not a previous state that does
// not decode.
func previousFingerprints(ctx context.Context, previous []byte) (map[string]string, error) {
	marks := map[string]string{}

	if len(previous) == 0 {
		return marks, nil
	}

	doc, err := decodeDeployment(ctx, previous)
	if err != nil {
		if errors.Is(err, ErrStateBound) || ctxread.Ended(err) {
			return nil, fmt.Errorf("read previous state: %w", err)
		}

		return marks, nil
	}

	entries, _ := resourceList(doc)

	for _, obj := range entries {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("read previous state: %w", err)
		}

		marks[resourceField(obj, "urn")] = fingerprintOf(obj)
	}

	return marks, nil
}

// stateOffset parses a list cursor: "" starts at the first resource.
func stateOffset(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}

	n, err := strconv.Atoi(cursor)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%w: resource cursor %q", ErrInvalidUpdate, cursor)
	}

	return n, nil
}

// findResource returns the index in the resources array and the object of
// the resource with urn, or ErrResourceNotFound.
func findResource(ctx context.Context, deployment []byte, urn string) (int, map[string]any, error) {
	doc, err := decodeDeployment(ctx, deployment)
	if err != nil {
		return 0, nil, err
	}

	top, ok := doc.(map[string]any)
	if !ok {
		return 0, nil, fmt.Errorf("%w: %q", ErrResourceNotFound, urn)
	}

	list, ok := top["resources"].([]any)
	if !ok {
		return 0, nil, fmt.Errorf("%w: %q", ErrResourceNotFound, urn)
	}

	for i, elem := range list {
		obj, ok := elem.(map[string]any)
		if !ok {
			continue
		}

		if text := resourceField(obj, "urn"); text != "" && text == urn {
			return i, obj, nil
		}
	}

	return 0, nil, fmt.Errorf("%w: %q", ErrResourceNotFound, urn)
}

// ReadStateResource returns one resource of deployment with its inputs and
// outputs masked. Missing inputs or outputs read as empty objects.
func ReadStateResource(ctx context.Context, deployment []byte, urn string) (StateDetail, error) {
	index, obj, err := findResource(ctx, deployment, urn)
	if err != nil {
		return StateDetail{}, err
	}

	if err := ctx.Err(); err != nil {
		return StateDetail{}, fmt.Errorf("read resource: %w", err)
	}

	masked := []string{}

	inputs := obj[fieldInputs]
	if inputs == nil {
		inputs = map[string]any{}
	}

	outputs := obj[fieldOutputs]
	if outputs == nil {
		outputs = map[string]any{}
	}

	base := "/resources/" + strconv.Itoa(index)

	// One budget covers the inputs and the outputs, so a resource cannot spend
	// the limit twice.
	var budget maskBudget

	if err := checkMaskWork(&budget, inputs, len(base)+len("/inputs")); err != nil {
		return StateDetail{}, err
	}

	if err := checkMaskWork(&budget, outputs, len(base)+len("/outputs")); err != nil {
		return StateDetail{}, err
	}

	detail := StateDetail{
		URN:      resourceField(obj, "urn"),
		Type:     resourceField(obj, "type"),
		Provider: resourceField(obj, "provider"),
		Parent:   resourceField(obj, "parent"),
		Inputs:   maskValue(inputs, base+"/inputs", &masked),
		Outputs:  maskValue(outputs, base+"/outputs", &masked),
		Masked:   masked,
	}

	if detail.Masked == nil {
		detail.Masked = []string{}
	}

	if err := ctx.Err(); err != nil {
		return StateDetail{}, fmt.Errorf("read resource: %w", err)
	}

	return detail, nil
}

// ReadStateOutputs returns the masked outputs of the stack resource of
// deployment. A deployment without a stack resource or without outputs
// reads as empty.
func ReadStateOutputs(ctx context.Context, deployment []byte) (StateOutputs, error) {
	doc, err := decodeDeployment(ctx, deployment)
	if err != nil {
		return StateOutputs{}, err
	}

	if err := ctx.Err(); err != nil {
		return StateOutputs{}, fmt.Errorf("read outputs: %w", err)
	}

	top, ok := doc.(map[string]any)
	if !ok {
		return StateOutputs{Outputs: map[string]any{}, Masked: []string{}}, nil
	}

	list, ok := top["resources"].([]any)
	if !ok {
		return StateOutputs{Outputs: map[string]any{}, Masked: []string{}}, nil
	}

	for i, elem := range list {
		obj, ok := elem.(map[string]any)
		if !ok {
			continue
		}

		if resourceField(obj, "type") != stackResourceType {
			continue
		}

		return maskStackOutputs(ctx, obj, i)
	}

	return StateOutputs{Outputs: map[string]any{}, Masked: []string{}}, nil
}

// maskStackOutputs masks the outputs of the stack resource obj at index. It
// checks the work bound before the walk and the context after it.
func maskStackOutputs(ctx context.Context, obj map[string]any, index int) (StateOutputs, error) {
	masked := []string{}

	outputs := obj[fieldOutputs]
	if outputs == nil {
		outputs = map[string]any{}
	}

	base := "/resources/" + strconv.Itoa(index) + "/outputs"

	var budget maskBudget

	if err := checkMaskWork(&budget, outputs, len(base)); err != nil {
		return StateOutputs{}, err
	}

	out := StateOutputs{
		Outputs: maskValue(outputs, base, &masked),
		Masked:  masked,
	}

	if err := ctx.Err(); err != nil {
		return StateOutputs{}, fmt.Errorf("read outputs: %w", err)
	}

	return out, nil
}

// secretEqual reports whether two secret values hold the same ciphertext.
// The comparison never decrypts: it compares the stored objects as encoded.
func secretEqual(a, b any) bool {
	rawA, err := json.Marshal(a)
	if err != nil {
		return false
	}

	rawB, err := json.Marshal(b)
	if err != nil {
		return false
	}

	return bytes.Equal(rawA, rawB)
}

// scalarEqual reports whether two plain values are equal. Numbers keep their
// exact encoding, so "1" and "1.0" differ.
func scalarEqual(a, b any) bool {
	switch typedA := a.(type) {
	case nil:
		return b == nil
	case string:
		text, ok := b.(string)

		return ok && text == typedA
	case bool:
		flag, ok := b.(bool)

		return ok && flag == typedA
	case json.Number:
		num, ok := b.(json.Number)

		return ok && string(num) == string(typedA)
	default:
		rawA, err := json.Marshal(a)
		if err != nil {
			return false
		}

		rawB, err := json.Marshal(b)
		if err != nil {
			return false
		}

		return bytes.Equal(rawA, rawB)
	}
}

// diffSecret handles a value pair where either side is a secret: an equal
// ciphertext is no change, a different one is one entry in secrets. It
// reports whether it handled the pair.
func diffSecret(a, b any, base string, secrets *[]string) bool {
	if !isSecret(a) && !isSecret(b) {
		return false
	}

	if isSecret(a) && isSecret(b) && secretEqual(a, b) {
		return true
	}

	*secrets = append(*secrets, base)

	return true
}

// diffMaps appends the child paths under base that differ between two
// objects.
func diffMaps(mapA, mapB map[string]any, base string, paths, secrets *[]string) {
	seen := map[string]bool{}
	for key := range mapA {
		seen[key] = true
	}

	for key := range mapB {
		seen[key] = true
	}

	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}

	slices.Sort(keys)

	for _, key := range keys {
		child := base + "/" + EscapePointerToken(key)
		valA, inA := mapA[key]
		valB, inB := mapB[key]

		if !inA || !inB {
			// A secret added or removed is a changed secret, as a
			// changed ciphertext is.
			if isSecret(valA) || isSecret(valB) {
				*secrets = append(*secrets, child)
			} else {
				*paths = append(*paths, child)
			}

			continue
		}

		diffValues(valA, valB, child, paths, secrets)
	}
}

// diffLists appends the child paths under base that differ between two
// arrays: a length change is one entry for the array itself.
func diffLists(listA, listB []any, base string, paths, secrets *[]string) {
	if len(listA) != len(listB) {
		*paths = append(*paths, base)

		return
	}

	for i := range listA {
		diffValues(listA[i], listB[i], base+"/"+strconv.Itoa(i), paths, secrets)
	}
}

// diffValues appends the resource-relative paths under base that differ
// between a and b. A secret on either side compares as ciphertext: an equal
// ciphertext is no change, a different one is one entry in secrets, never in
// paths and never a value.
func diffValues(a, b any, base string, paths, secrets *[]string) {
	if diffSecret(a, b, base, secrets) {
		return
	}

	if mapA, ok := a.(map[string]any); ok {
		if mapB, ok := b.(map[string]any); ok {
			diffMaps(mapA, mapB, base, paths, secrets)

			return
		}
	}

	if listA, ok := a.([]any); ok {
		if listB, ok := b.([]any); ok {
			diffLists(listA, listB, base, paths, secrets)

			return
		}
	}

	if !scalarEqual(a, b) {
		*paths = append(*paths, base)
	}
}

// resourceDiff holds the changed paths and secret paths of one resource
// present in both versions.
type resourceDiff struct {
	paths   []string
	secrets []string
}

// diffResource returns the changed paths and secret paths of one resource
// present in both versions. Only the identity fields (type, provider,
// parent) with the inputs and outputs mark a resource changed; other stored
// fields do not. The result holds empty slices, never nil, when nothing
// changed.
func diffResource(from, to map[string]any) resourceDiff {
	out := resourceDiff{paths: []string{}, secrets: []string{}}

	for _, field := range []string{"type", "provider", "parent"} {
		if resourceField(from, field) != resourceField(to, field) {
			out.paths = append(out.paths, "/"+field)
		}
	}

	fromInputs := from[fieldInputs]
	if fromInputs == nil {
		fromInputs = map[string]any{}
	}

	toInputs := to[fieldInputs]
	if toInputs == nil {
		toInputs = map[string]any{}
	}

	diffValues(fromInputs, toInputs, "/inputs", &out.paths, &out.secrets)

	fromOutputs := from[fieldOutputs]
	if fromOutputs == nil {
		fromOutputs = map[string]any{}
	}

	toOutputs := to[fieldOutputs]
	if toOutputs == nil {
		toOutputs = map[string]any{}
	}

	diffValues(fromOutputs, toOutputs, "/outputs", &out.paths, &out.secrets)

	slices.Sort(out.paths)
	slices.Sort(out.secrets)

	return out
}

// resourcesByURN maps each URN of entries to its object.
func resourcesByURN(entries []map[string]any) map[string]map[string]any {
	out := make(map[string]map[string]any, len(entries))
	for _, obj := range entries {
		out[resourceField(obj, "urn")] = obj
	}

	return out
}

// diffMismatch holds the sorted diff entries of two deployments before
// paging, with the count of skipped entries without a URN.
type diffMismatch struct {
	added     []string
	removed   []string
	changed   []StateDiffChanged
	differing []string
	skipped   int
}

// collectDiff compares the resources by URN: added holds the URNs only in
// to, removed those only in from, and changed those in both with a change.
// Differing holds the sorted URNs that differ in any way.
func collectDiff(fromByURN, toByURN map[string]map[string]any) diffMismatch {
	var out diffMismatch

	for urn := range toByURN {
		if _, ok := fromByURN[urn]; !ok {
			out.added = append(out.added, urn)
			out.differing = append(out.differing, urn)
		}
	}

	for urn := range fromByURN {
		if _, ok := toByURN[urn]; !ok {
			out.removed = append(out.removed, urn)
			out.differing = append(out.differing, urn)
		}
	}

	for urn, fromObj := range fromByURN {
		toObj, ok := toByURN[urn]
		if !ok {
			continue
		}

		entry := diffResource(fromObj, toObj)
		if len(entry.paths) == 0 && len(entry.secrets) == 0 {
			continue
		}

		out.changed = append(
			out.changed,
			StateDiffChanged{URN: urn, ChangedPaths: entry.paths, ChangedSecrets: entry.secrets},
		)
		out.differing = append(out.differing, urn)
	}

	// Sort for a stable page across calls.
	slices.Sort(out.added)
	slices.Sort(out.removed)
	slices.SortFunc(out.changed, func(a, b StateDiffChanged) int {
		return strings.Compare(a.URN, b.URN)
	})
	slices.Sort(out.differing)

	return out
}

// boundedDiff scans the work of the diff, walks the matched resources, and
// checks ctx after the walk. It returns ErrStateBound before the walk builds
// any path when the scan is past the budget.
func boundedDiff(ctx context.Context, fromByURN, toByURN map[string]map[string]any) (diffMismatch, error) {
	if err := checkDiffWork(fromByURN, toByURN); err != nil {
		return diffMismatch{}, err
	}

	mismatch := collectDiff(fromByURN, toByURN)

	// Defense in depth: the scan above bounds the work before the walk; this
	// check stops a canceled request after the walk and does not rely on it.
	if err := ctx.Err(); err != nil {
		return diffMismatch{}, fmt.Errorf("diff states: %w", err)
	}

	return mismatch, nil
}

// checkDiffWork returns ErrStateBound when the diff of the matched resources
// of fromByURN and toByURN could cost more than maxMaskWorkBytes. One budget
// covers the inputs and the outputs of both sides of every matched resource,
// so neither a side nor a resource can spend the limit twice. It builds no
// path. Resources in only one side build no path and cost nothing here.
//
// Defense in depth: the decoder bounds the depth of each document; this scan
// adds the work bound and does not rely on the decoder or on the handler.
func checkDiffWork(fromByURN, toByURN map[string]map[string]any) error {
	var budget maskBudget

	for urn, fromObj := range fromByURN {
		toObj, ok := toByURN[urn]
		if !ok {
			continue
		}

		for _, obj := range []map[string]any{fromObj, toObj} {
			if err := chargeResourceWork(&budget, obj); err != nil {
				return err
			}
		}
	}

	return nil
}

// chargeResourceWork charges the inputs and the outputs of one resource side
// to budget.
func chargeResourceWork(budget *maskBudget, obj map[string]any) error {
	for _, field := range []string{fieldInputs, fieldOutputs} {
		value := obj[field]
		if value == nil {
			continue
		}

		if err := checkMaskWork(budget, value, len("/")+len(field)); err != nil {
			return err
		}
	}

	return nil
}

// pageDiff returns the page of mismatch at offset with at most limit
// differing URNs.
func pageDiff(mismatch diffMismatch, offset, limit int) StateDiff {
	page := StateDiff{
		Added:      []string{},
		Removed:    []string{},
		Changed:    []StateDiffChanged{},
		NextCursor: "",
		Incomplete: mismatch.skipped > 0,
		Reason:     "",
	}
	if mismatch.skipped > 0 {
		page.Reason = "the deployment holds entries without a URN that the server skips"
	}

	if offset >= len(mismatch.differing) {
		return page
	}

	end := min(offset+limit, len(mismatch.differing))
	window := map[string]bool{}
	for _, urn := range mismatch.differing[offset:end] {
		window[urn] = true
	}

	for _, urn := range mismatch.added {
		if window[urn] {
			page.Added = append(page.Added, urn)
		}
	}

	for _, urn := range mismatch.removed {
		if window[urn] {
			page.Removed = append(page.Removed, urn)
		}
	}

	for _, entry := range mismatch.changed {
		if window[entry.URN] {
			page.Changed = append(page.Changed, entry)
		}
	}

	if end < len(mismatch.differing) {
		page.NextCursor = strconv.Itoa(end)
	}

	return page
}

// DiffStates returns the diff of two deployments: from is the older
// deployment, to is the newer one. Added holds the sorted URNs only in to,
// Removed the sorted URNs only in from, and Changed the sorted resources in
// both with a change. Cursor is "" or the NextCursor of an earlier page;
// limit is 1 to 500 and counts differing URNs. Resources keep sorted URN
// order across versions; matching across versions uses the URN.
//
// The diff builds one path for each differing value, so a hostile pair of
// states could spend much memory. One budget covers the inputs and the
// outputs of both sides of every matched resource. A pair past the budget
// answers ErrStateBound before the diff builds any path.
func DiffStates(ctx context.Context, from, to []byte, cursor string, limit int) (StateDiff, error) {
	offset, err := stateOffset(cursor)
	if err != nil {
		return StateDiff{}, err
	}

	if limit <= 0 || limit > maxStateLimit {
		return StateDiff{}, fmt.Errorf("%w: resource limit %d, want 1 to %d", ErrInvalidUpdate, limit, maxStateLimit)
	}

	fromDoc, err := decodeDeployment(ctx, from)
	if err != nil {
		return StateDiff{}, err
	}

	toDoc, err := decodeDeployment(ctx, to)
	if err != nil {
		return StateDiff{}, err
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return StateDiff{}, fmt.Errorf("diff states: %w", ctxErr)
	}

	fromEntries, fromSkipped := resourceList(fromDoc)
	toEntries, toSkipped := resourceList(toDoc)

	if (fromEntries == nil && fromSkipped > 0) || (toEntries == nil && toSkipped > 0) {
		return StateDiff{
			Added:      []string{},
			Removed:    []string{},
			Changed:    []StateDiffChanged{},
			NextCursor: "",
			Incomplete: true,
			Reason:     "the deployment holds no resources array",
		}, nil
	}

	mismatch, err := boundedDiff(ctx, resourcesByURN(fromEntries), resourcesByURN(toEntries))
	if err != nil {
		return StateDiff{}, err
	}

	mismatch.skipped = fromSkipped + toSkipped

	return pageDiff(mismatch, offset, limit), nil
}
