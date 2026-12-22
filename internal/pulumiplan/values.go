package pulumiplan

import (
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/pkg/changeorder"
)

const (
	// secretText is what `pulumi preview --json` writes in place of a secret
	// value.
	secretText = "[secret]"
	// computedText is what the Pulumi CLI writes in place of a value that is
	// not known before the apply.
	computedText = "04da6b54-80e4-46f7-96ec-b56ff0331ba9"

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
		if signature, special := v[signatureKey]; special && !c.reveal {
			switch signature {
			case assetSig, archiveSig, bytesSig, referenceSig:
			case secretSig:
				return hide(changeorder.MaskSensitive, v)
			default:
				return hide(changeorder.MaskUnclassified, v)
			}
		}

		fields := make(map[string]*planread.Node, len(v))
		for key, item := range v {
			fields[key] = c.node(item)
		}

		return planread.Object(fields)
	default:
		return planread.Scalar(v)
	}
}

// textNode classifies one text.
func textNode(text string) *planread.Node {
	switch {
	case strings.Contains(text, computedText):
		return planread.Unknown()
	case text == secretText:
		return planread.Masked(changeorder.MaskNotStored, text)
	default:
		return planread.Scalar(text)
	}
}

// hide returns the masked node of value. A value with an unknown part stays
// unknown, so that a mask never hides that the plan leaves something open.
func hide(reason changeorder.MaskReason, value any) *planread.Node {
	if holdsUnknown(value) {
		return planread.SensitiveUnknown()
	}

	return planread.Masked(reason, value)
}

// holdsUnknown reports whether a part of value is not known before the apply.
func holdsUnknown(value any) bool {
	switch v := value.(type) {
	case string:
		return strings.Contains(v, computedText)
	case []any:
		return slices.ContainsFunc(v, holdsUnknown)
	case map[string]any:
		for _, item := range v {
			if holdsUnknown(item) {
				return true
			}
		}

		return false
	default:
		return false
	}
}
