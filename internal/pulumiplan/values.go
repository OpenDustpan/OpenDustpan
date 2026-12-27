package pulumiplan

import (
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/internal/plansummary"
)

const (
	// secretText is what `pulumi preview --json` writes in place of a secret
	// value.
	secretText = "[secret]"
	// computedText is what the Pulumi CLI writes in place of a value that is
	// not known before the apply. The texts after it are the ones that Pulumi
	// has for the other types.
	computedText    = "04da6b54-80e4-46f7-96ec-b56ff0331ba9"
	computedBool    = "1c4a061d-8072-4f0a-a4cb-0ff528b18fe7"
	computedNumber  = "3eeb2bf0-c639-47a8-9e75-3b44932eb421"
	computedList    = "6a19a0b0-7e62-4c92-b797-7f8e31da9cc2"
	computedAsset   = "030794c1-ac77-496b-92df-f27374a8bd58"
	computedArchive = "e48ece36-62e2-4504-bad9-02848725956a"
	computedObject  = "dd056dcd-154b-4c76-9bd3-c8f88648b5ff"

	// signatureKey marks an object that holds a special value of Pulumi. The
	// value of the key names the kind.
	signatureKey = "4dabf18193072939515e22adb298388d"
	secretSig    = "1b47061264138c4ac30d75fd1eb44270"
	referenceSig = "5cf8f73096256a8f31e491e813e4eb8e"
	bytesSig     = "803fd3297a5875dc03ca845dda5d2a98"
	assetSig     = "c44067f5952c0a294b673a41bacd8c17"
	archiveSig   = "0def7320c3a5731c473e5ecbe6d01bc7"
)

// classifier turns the inputs of a resource into classified nodes.
type classifier struct {
	// reveal shows each value that the preview holds.
	reveal bool
}

// node classifies one value.
//
// The Pulumi CLI writes a text in place of each secret, so a preview holds no
// secret and no mark of its own. The reader also masks the two forms that the
// CLI writes in other documents: an object with the signature of a secret, and
// an object with a signature that the reader does not know.
func (c classifier) node(value any) *planread.Node {
	switch v := value.(type) {
	case string:
		return textNode(v)
	case []any:
		items := make([]*planread.Node, len(v))
		for i, item := range v {
			items[i] = c.node(item)
		}

		return planread.List(items)
	case map[string]any:
		return c.object(v)
	default:
		return planread.Scalar(v)
	}
}

// object classifies an object, or a special value of Pulumi.
func (c classifier) object(value map[string]any) *planread.Node {
	signature, special := value[signatureKey]

	if special && !c.reveal {
		switch signature {
		case assetSig, archiveSig, bytesSig, referenceSig:
		case secretSig:
			return hide(plansummary.MaskSensitive, value)
		default:
			return hide(plansummary.MaskUnclassified, value)
		}
	}

	fields := make(map[string]*planread.Node, len(value))

	for key, item := range value {
		// A key that is not known has no path of its own.
		if isComputed(key) {
			return planread.Unknown(1)
		}

		// Read each value one time: a second read of a signature doubles the work
		// at each level of nested signatures.
		if key == signatureKey {
			fields[key] = c.signatureNode(item)
		} else {
			fields[key] = c.node(item)
		}
	}

	// The CLI writes a reference to a resource whose ID is not known with an
	// empty ID.
	if signature == referenceSig && value["id"] == "" {
		fields["id"] = planread.Unknown(1)
	}

	return planread.Object(fields)
}

// signatureNode classifies the signature of an object. A signature is a constant
// of Pulumi and no part of the value. The texts that stand for a secret or for an
// unknown value are no constant.
func (c classifier) signatureNode(signature any) *planread.Node {
	if text, ok := signature.(string); ok && text != secretText && !isComputed(text) {
		return planread.Constant(text)
	}

	return c.node(signature)
}

// textNode classifies one text.
func textNode(text string) *planread.Node {
	switch {
	case isComputed(text):
		return planread.Unknown(1)
	case text == secretText:
		return planread.Masked(plansummary.MaskNotStored, text)
	default:
		return planread.Scalar(text)
	}
}

// isComputed reports whether text holds the mark of a value that is not known
// before the apply.
func isComputed(text string) bool {
	return slices.ContainsFunc([]string{
		computedText, computedBool, computedNumber, computedList, computedAsset, computedArchive, computedObject,
	}, func(mark string) bool { return strings.Contains(text, mark) })
}

// hide returns the masked node of value. A value with an unknown part stays
// unknown, so that a mask never hides that the plan leaves something open.
func hide(reason plansummary.MaskReason, value map[string]any) *planread.Node {
	known := classifier{reveal: true}.object(value).Known()
	if !holdsUnknown(value) {
		return planread.MaskedWith(reason, value, known)
	}

	return planread.MaskedUnknown(reason, 1, known)
}

// holdsUnknown reports whether a part of value is not known before the apply.
func holdsUnknown(value any) bool {
	switch v := value.(type) {
	case string:
		return isComputed(v)
	case []any:
		return slices.ContainsFunc(v, holdsUnknown)
	case map[string]any:
		for key, item := range v {
			if isComputed(key) || holdsUnknown(item) {
				return true
			}
		}

		return false
	default:
		return false
	}
}
