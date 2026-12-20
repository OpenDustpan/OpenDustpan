package sessionkeysvc

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"opendustpan.org/opendustpan/pkg/session"
)

// A purpose key is a key that the ring computes in memory from one session
// key version for one purpose. The key of a purpose is
// HKDF-SHA-256(version, no salt, info = the purpose label), and a MAC of the
// key covers the label, the key ID and the payload. The key is never
// stored, and a retire of its version ends it.

// purposeKeyLength is the length of a purpose key, and of its MAC, in bytes.
const purposeKeyLength = sha256.Size

// purposeLabelForm is the form of each purpose label: the project, the use
// and a version.
var purposeLabelForm = regexp.MustCompile(`^opendustpan [a-z][a-z0-9-]{2,40} v[1-9]\d*$`)

// Purpose names one use of a purpose key. Only this package declares a
// value, so no label comes from input. The zero Purpose is no purpose.
type Purpose struct {
	label string
}

// PurposePluginDownloadURL returns the purpose of the signed download URL
// of a Pulumi plugin.
func PurposePluginDownloadURL() Purpose {
	return Purpose{label: "opendustpan plugin-download-url v1"}
}

// PurposeRegistryFileURL returns the purpose of the signed file URLs of the
// OpenTofu registry protocols: a provider file, a mirror file and a module
// archive.
func PurposeRegistryFileURL() Purpose {
	return Purpose{label: "opendustpan registry-file-url v1"}
}

// String returns the purpose label.
func (p Purpose) String() string {
	return p.label
}

// Purposes returns each declared purpose, in label order.
func Purposes() []Purpose {
	return []Purpose{PurposePluginDownloadURL(), PurposeRegistryFileURL()}
}

// validPurpose returns ErrInvalid for the zero Purpose and for a label
// outside the form of a purpose label.
func validPurpose(p Purpose) error {
	if p.label == "" {
		return fmt.Errorf("%w: no purpose", session.ErrInvalid)
	}

	// Defense in depth: only this package declares a Purpose, and a test
	// checks each label. This check stays so that a label that a later edit
	// gets wrong cannot derive a key.
	if !purposeLabelForm.MatchString(p.label) {
		return fmt.Errorf("%w: a purpose label outside its form", session.ErrInvalid)
	}

	return nil
}

// PurposeKey is the key of one purpose from one session key version. It
// gives a MAC and a verify, never its bytes. Its formats show the purpose
// label and the key ID only.
type PurposeKey struct {
	purpose Purpose
	keyID   string
	key     []byte
}

// derivePurposeKey returns the key of p from the version id with the bytes
// version. The caller holds the version.
func derivePurposeKey(p Purpose, id string, version []byte) (PurposeKey, error) {
	key, err := hkdf.Key(sha256.New, version, nil, p.label, purposeKeyLength)
	if err != nil {
		return PurposeKey{purpose: Purpose{label: ""}, keyID: "", key: nil},
			fmt.Errorf("derive the purpose key %s of %s: %w", p.label, id, session.ErrInvalid)
	}

	return PurposeKey{purpose: p, keyID: id, key: key}, nil
}

// Purpose returns the purpose of k.
func (k PurposeKey) Purpose() Purpose {
	return k.purpose
}

// KeyID returns the ID of the session key version of k.
func (k PurposeKey) KeyID() string {
	return k.keyID
}

// MAC returns the HMAC-SHA-256 of payload under k, 32 bytes. The MAC input
// holds the purpose label and the key ID too. The zero PurposeKey gives nil.
func (k PurposeKey) MAC(payload []byte) []byte {
	if len(k.key) != purposeKeyLength {
		return nil
	}

	m := hmac.New(sha256.New, k.key)
	m.Write(k.macInput(payload))

	return m.Sum(nil)
}

// Verify returns ErrPurposeMAC when mac is not the MAC of payload under k.
// It compares in constant time. The zero PurposeKey verifies nothing.
func (k PurposeKey) Verify(payload, mac []byte) error {
	// Defense in depth: hmac.Equal refuses a MAC of another length too. This
	// check stays so that a short MAC never reaches the comparison, and the
	// zero key never verifies.
	if len(mac) != purposeKeyLength || len(k.key) != purposeKeyLength {
		return session.ErrPurposeMAC
	}

	if !hmac.Equal(k.MAC(payload), mac) {
		return session.ErrPurposeMAC
	}

	return nil
}

// String names the purpose and the key ID, never the key.
func (k PurposeKey) String() string {
	return "purpose key " + k.purpose.label + " " + k.keyID
}

// GoString gives the same text as String, so %#v holds no key.
func (k PurposeKey) GoString() string {
	return k.String()
}

// Format writes String for each verb, so no verb prints the key bytes.
func (k PurposeKey) Format(f fmt.State, _ rune) {
	if _, err := fmt.Fprint(f, k.String()); err != nil {
		return
	}
}

// LogValue gives the purpose label and the key ID only.
func (k PurposeKey) LogValue() slog.Value {
	return slog.GroupValue(slog.String("purpose", k.purpose.label), slog.String("key_id", k.keyID))
}

// macInput returns the MAC input: the label, a zero byte, the key ID, a zero
// byte and the payload. A label and a key ID hold no zero byte.
func (k PurposeKey) macInput(payload []byte) []byte {
	in := make([]byte, 0, len(k.purpose.label)+len(k.keyID)+2+len(payload))
	in = append(in, k.purpose.label...)
	in = append(in, 0)
	in = append(in, k.keyID...)
	in = append(in, 0)

	return append(in, payload...)
}

// PurposeKeys is the port that a signer of a URL uses. The port writes no
// audit entry: the caller writes one for each refusal of a verify. Each
// method answers ErrRingStale when the ring did not reload within
// RingStaleAfter.
type PurposeKeys interface {
	// SigningKey returns the key of p from the version that seals now. It
	// returns ErrInvalid for the zero Purpose, and ErrNoSealingKey when no
	// version seals.
	SigningKey(ctx context.Context, p Purpose) (PurposeKey, error)
	// VerifyingKey returns the key of p from the version keyID. It returns
	// ErrInvalid for the zero Purpose or a key ID outside ValidKeyID, and
	// ErrPurposeKeyUnknown for a version that the ring does not hold or
	// retired.
	VerifyingKey(ctx context.Context, p Purpose, keyID string) (PurposeKey, error)
	// SealToRetire returns the shortest time from the last signing with a
	// version to its retirement: MaxLengthBound. A signer refuses to start
	// when its own validity is not shorter. A retire of each version and a
	// restore end values earlier, on purpose.
	SealToRetire() time.Duration
}
