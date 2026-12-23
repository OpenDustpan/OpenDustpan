// Package totp checks the time-based one-time codes of RFC 6238: 6 digits,
// steps of 30 seconds and HMAC-SHA-1, which each authenticator app supports.
// The single use of a step and the counts of wrong codes belong to the store
// of the factor, not to this package.
package totp

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 apps use HMAC-SHA-1, and HMAC does not need collision resistance.
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
)

// Digits is the count of digits of a code.
const Digits = 6

// Step is the length of one time step.
const Step = 30 * time.Second

// SecretBytes is the length of a secret, the size of the HMAC-SHA-1 output.
const SecretBytes = 20

// Skew is the count of steps before and after the step of the clock that the
// check accepts, for the clock drift of a phone.
const Skew = 1

// sealScope is the installation scope of the data key of the secrets.
const sealScope = "mfa-totp"

// The dynamic truncation of RFC 4226, section 5.3: the low 4 bits of the last
// byte give the offset, and the top bit of the 4 bytes there is dropped.
const (
	offsetMask = 0x0f
	valueMask  = 0x7fffffff
	modulo     = 1_000_000
)

// ErrInvalid reports a secret, a code or a factor of a form that is not valid.
var ErrInvalid = errors.New("invalid TOTP value")

// Sealer seals and opens the secret of a factor, bound to the factor.
// *secret.InstallationSecrets meets it.
type Sealer interface {
	SealBound(ctx context.Context, id string, binding, plaintext []byte) ([]byte, error)
	OpenBound(ctx context.Context, id string, binding, ciphertext []byte) ([]byte, error)
}

// Codes checks the codes of sealed factors.
type Codes struct {
	sealer Sealer
}

// New returns Codes over s. It returns ErrInvalid for a nil s.
func New(s Sealer) (*Codes, error) {
	if s == nil {
		return nil, fmt.Errorf("%w: no sealer", ErrInvalid)
	}

	return &Codes{sealer: s}, nil
}

// NewSecret returns a random secret.
func NewSecret() ([]byte, error) {
	b := make([]byte, SecretBytes)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("random bytes: %w", err)
	}

	return b, nil
}

// Seal seals the secret of the factor ref. The seal binds the person and the
// factor, so a sealed value that is copied to another row does not open.
func (c *Codes) Seal(ctx context.Context, ref stepup.TOTPRef, secret []byte) ([]byte, error) {
	if len(secret) != SecretBytes || ref.PersonID == "" || ref.ID == "" {
		return nil, fmt.Errorf("%w: secret or factor", ErrInvalid)
	}

	sealed, err := c.sealer.SealBound(ctx, sealScope, binding(ref), secret)
	if err != nil {
		return nil, fmt.Errorf("seal the TOTP secret: %w", err)
	}

	return sealed, nil
}

// Match reports whether code is a code of the factor f at the time at, and
// returns its time step. The caller counts the attempt before this call and
// accepts the step once after it.
func (c *Codes) Match(ctx context.Context, f *stepup.TOTP, code string, at time.Time) (int64, bool, error) {
	if !ValidCode(code) {
		return 0, false, nil
	}

	secret, err := c.sealer.OpenBound(ctx, sealScope, binding(stepup.TOTPRef{PersonID: f.PersonID, ID: f.ID}), f.Sealed)
	if err != nil {
		return 0, false, fmt.Errorf("open the TOTP secret: %w", err)
	}

	if len(secret) != SecretBytes {
		return 0, false, fmt.Errorf("%w: secret length", ErrInvalid)
	}

	var (
		found int64
		ok    int
	)

	// Each step is compared, also after a match, so that the time of the check
	// does not tell which step matched.
	now := StepOf(at)
	for step := now - Skew; step <= now+Skew; step++ {
		same := subtle.ConstantTimeCompare([]byte(Code(secret, step)), []byte(code))
		if same == 1 {
			found = step
		}

		ok |= same
	}

	return found, ok == 1, nil
}

// ValidCode reports whether code has exactly Digits ASCII digits.
func ValidCode(code string) bool {
	if len(code) != Digits {
		return false
	}

	for i := range len(code) {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}

	return true
}

// StepOf returns the time step of at.
func StepOf(at time.Time) int64 {
	return at.Unix() / int64(Step/time.Second)
}

// Code returns the code of secret at step (RFC 4226, section 5.3). A step below
// 0, which is a time before 1970, has no code: it returns "", which no input
// matches, because Match takes 6 digits only.
func Code(secret []byte, step int64) string {
	if step < 0 {
		return ""
	}

	var msg [8]byte

	binary.BigEndian.PutUint64(msg[:], uint64(step))

	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)

	at := sum[len(sum)-1] & offsetMask
	n := binary.BigEndian.Uint32(sum[at:at+4]) & valueMask

	return fmt.Sprintf("%0*d", Digits, n%modulo)
}

func binding(ref stepup.TOTPRef) []byte {
	// Neither ID can hold a zero byte, so two factors never share a binding.
	return []byte(ref.PersonID + "\x00" + ref.ID)
}
