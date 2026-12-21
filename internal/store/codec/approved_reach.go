package codec

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// EncodeApprovedReach encodes a set in action order, then object name order,
// then stable target order.
// The empty set has no text.
func EncodeApprovedReach(reach []access.HeldAction) (string, error) {
	if len(reach) == 0 {
		return "", nil
	}

	pairs := make([][2]string, len(reach))
	seen := make(map[[2]string]bool, len(reach))
	for i := range reach {
		held := &reach[i]
		target := approvedTarget(held.Object)
		name := held.Object.String()
		if held.Object.IsUnit() || held.Object.IsCollection() {
			name = target + ":" + name
		}

		// Defense in depth: a caller can construct an object without parsing
		// it. Refuse any object that its stored name cannot reproduce.
		obj, err := parseApprovedObject(name)
		if err != nil || obj != held.Object {
			return "", fmt.Errorf("%w: invalid approved reach object", access.ErrInvalid)
		}

		if _, ok := access.FamilyOf(held.Action); !ok {
			return "", fmt.Errorf("%w: approved reach", access.ErrUnknownAction)
		}

		key := [2]string{string(held.Action), target}
		if seen[key] || (i > 0 && !approvedReachBefore(&reach[i-1], held)) {
			return "", fmt.Errorf("%w: approved reach pairs must be unique and in order", access.ErrInvalid)
		}
		seen[key] = true
		pairs[i] = [2]string{string(held.Action), name}
	}

	data, err := json.Marshal(pairs)
	if err != nil {
		return "", fmt.Errorf("%w: cannot encode approved reach", access.ErrInvalid)
	}

	return string(data), nil
}

// A unit or collection uses kind:ID:reference in storage. IDs cannot
// contain a colon. Only kind:ID identifies the target. The original
// reference supplies the display text and sort order.
func approvedTarget(obj identity.Object) string {
	switch {
	case obj.IsUnit():
		return "unit:" + obj.UnitID()
	case obj.IsCollection():
		return "collection:" + obj.CollectionID()
	default:
		return obj.String()
	}
}

func parseApprovedObject(text string) (identity.Object, error) {
	// A namespace can be named unit or collection. Only a kind with a colon
	// after it starts a stable target.
	kind, rest, found := strings.Cut(text, ":")
	if found && (kind == "unit" || kind == "collection") {
		return parseStableTarget(kind, rest)
	}
	obj, err := identity.ParseObject(text)
	// Defense in depth: the encode check of the object and the canonical text
	// check of the decode also refuse a unit or a collection with no stable
	// ID. This check stays so that a new caller cannot read one by its name.
	if err != nil || obj.IsUnit() || obj.IsCollection() {
		return identity.Object{}, fmt.Errorf("%w: invalid approved reach object", access.ErrInvalid)
	}
	return obj, nil
}

func parseStableTarget(kind, rest string) (identity.Object, error) {
	const maxIDLength = 64
	id, ref, _ := strings.Cut(rest, ":")
	obj, err := identity.ParseObject(ref)
	if err != nil || !ident.Valid(id, maxIDLength) {
		return identity.Object{}, fmt.Errorf("%w: invalid approved reach target", access.ErrInvalid)
	}
	// The ID prefix must match the tool of the reference: a stack ID for a
	// Pulumi reference and a workspace ID for an OpenTofu reference. Else the
	// label that an approver reads names another kind of unit than the ID.
	// Only a unit reference has a tool, so validUnitID also checks the kind.
	if kind == "unit" && validUnitID(obj.Tool(), id) {
		return obj.WithUnitID(id), nil
	}
	if kind == "collection" && obj.IsCollection() && validReachID(id, "col-") {
		return obj.WithCollectionID(id), nil
	}
	return identity.Object{}, fmt.Errorf("%w: invalid approved reach target", access.ErrInvalid)
}

// validUnitID reports whether id is a stable ID of a unit of tool: a stack ID
// for the Pulumi CLI and a workspace ID for OpenTofu.
func validUnitID(tool, id string) bool {
	switch tool {
	case stack.InventoryTool:
		return validReachID(id, "stk-")
	case workspace.InventoryTool:
		return validReachID(id, "ws-")
	default:
		return false
	}
}

func validReachID(id, prefix string) bool {
	return strings.HasPrefix(id, prefix) && len(id) > len(prefix)
}

// approvedReachBefore reports whether a comes before b: by action, then by
// the reference of the object, then by its stable target. Two units or two
// collections can have the same reference and different stable IDs, for
// example after a delete and a new one with the same name. The stable target
// gives them one order.
func approvedReachBefore(a, b *access.HeldAction) bool {
	if a.Action != b.Action {
		return a.Action < b.Action
	}

	if an, bn := a.Object.String(), b.Object.String(); an != bn {
		return an < bn
	}

	return approvedTarget(a.Object) < approvedTarget(b.Object)
}

// checkReachUTF8 refuses text that is not valid UTF-8.
//
// Defense in depth: the canonical text check of DecodeApprovedReach also
// refuses invalid UTF-8, because JSON decoding replaces it. This check stays
// so that the text is refused before JSON decoding reads it.
func checkReachUTF8(text string) error {
	if !utf8.ValidString(text) {
		return fmt.Errorf("%w: invalid approved reach UTF-8", access.ErrInvalid)
	}

	return nil
}

// DecodeApprovedReach accepts only the text that EncodeApprovedReach produces.
// It returns nil for the empty set.
func DecodeApprovedReach(text string) ([]access.HeldAction, error) {
	if text == "" {
		return nil, nil
	}

	if err := checkReachUTF8(text); err != nil {
		return nil, err
	}

	var pairs [][]*string
	if err := json.Unmarshal([]byte(text), &pairs); err != nil {
		return nil, fmt.Errorf("%w: invalid approved reach JSON", access.ErrInvalid)
	}

	reach := make([]access.HeldAction, len(pairs))
	for i, pair := range pairs {
		if len(pair) != 2 || pair[0] == nil || pair[1] == nil {
			return nil, fmt.Errorf("%w: invalid approved reach pair", access.ErrInvalid)
		}

		obj, err := parseApprovedObject(*pair[1])
		if err != nil {
			return nil, err
		}
		reach[i] = access.HeldAction{Action: identity.Action(*pair[0]), Object: obj}
	}

	// JSON decoding alone accepts white space, escapes, null and other
	// spellings, and replaces invalid Unicode. This check is the only one that
	// refuses them: compare the original bytes with the canonical text.
	canonical, err := EncodeApprovedReach(reach)
	if err != nil {
		return nil, err
	}
	if canonical != text {
		return nil, fmt.Errorf("%w: approved reach text is not canonical", access.ErrInvalid)
	}

	return reach, nil
}
