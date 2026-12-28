package totp_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/totp"
)

// boundSealer keeps the binding in front of the value, and refuses another
// binding.
type boundSealer struct{}

var errOpen = errors.New("cannot open")

func (boundSealer) SealBound(_ context.Context, id string, binding, plaintext []byte) ([]byte, error) {
	return bytes.Join([][]byte{[]byte(id), binding, plaintext}, []byte("|")), nil
}

func (boundSealer) OpenBound(_ context.Context, id string, binding, ciphertext []byte) ([]byte, error) {
	prefix := bytes.Join([][]byte{[]byte(id), binding, nil}, []byte("|"))

	out, ok := bytes.CutPrefix(ciphertext, prefix)
	if !ok {
		return nil, errOpen
	}

	return out, nil
}

// TestCodeMatchesRFC6238 checks the last 6 digits of the SHA-1 vectors of
// RFC 6238, appendix B.
func TestCodeMatchesRFC6238(t *testing.T) {
	t.Parallel()

	secret := []byte("12345678901234567890")

	for unix, want := range map[int64]string{
		59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037",
		20000000000: "353130",
	} {
		if got := totp.Code(secret, totp.StepOf(time.Unix(unix, 0))); got != want {
			t.Errorf("code at %d = %s, want %s", unix, got, want)
		}
	}
}

// TestCodeOfNegativeStepIsEmpty checks that a time before 1970 gives no code.
func TestCodeOfNegativeStepIsEmpty(t *testing.T) {
	t.Parallel()

	if got := totp.Code([]byte("12345678901234567890"), -1); got != "" {
		t.Errorf("code at step -1 = %q, want none", got)
	}
}

func factorOf(t *testing.T, c *totp.Codes, secret []byte) *stepup.TOTP {
	t.Helper()

	ref := stepup.TOTPRef{PersonID: "prn-alice", ID: "tot-1"}

	sealed, err := c.Seal(t.Context(), ref, secret)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}

	return &stepup.TOTP{
		ID: ref.ID, PersonID: ref.PersonID, Sealed: sealed, Pending: false, PendingUntil: time.Time{}, LastStep: 0,
		Failures: 0, LockedUntil: time.Time{}, Disabled: false,
	}
}

func TestMatchAcceptsOneStepOfDrift(t *testing.T) {
	t.Parallel()

	c, err := totp.New(boundSealer{})
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	secret, err := totp.NewSecret()
	if err != nil {
		t.Fatalf("secret: %v", err)
	}

	f, at := factorOf(t, c, secret), time.Unix(1_800_000_000, 0)
	now := totp.StepOf(at)

	for drift, want := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		step, ok, matchErr := c.Match(t.Context(), f, totp.Code(secret, now+drift), at)
		if matchErr != nil || ok != want || (ok && step != now+drift) {
			t.Errorf("drift %d = step %d, %t, %v; want %t", drift, step, ok, matchErr, want)
		}
	}
}

func TestMatchRefusesHostileValues(t *testing.T) {
	t.Parallel()

	c, err := totp.New(boundSealer{})
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	secret := bytes.Repeat([]byte{7}, totp.SecretBytes)
	f, at := factorOf(t, c, secret), time.Unix(1_800_000_000, 0)
	good := totp.Code(secret, totp.StepOf(at))

	for _, code := range []string{"", good[:5], good + "0", " " + good[1:], "12345a", "+12345", "１２３４５６", good + "\x00"} {
		if _, ok, matchErr := c.Match(t.Context(), f, code, at); ok || matchErr != nil {
			t.Errorf("code %q = %t, %v; want a refusal with no error", code, ok, matchErr)
		}
	}

	// A sealed secret that is copied to the row of another person or factor
	// does not open.
	for _, ref := range []stepup.TOTPRef{{PersonID: "prn-bob", ID: f.ID}, {PersonID: f.PersonID, ID: "tot-2"}} {
		moved := *f
		moved.PersonID, moved.ID = ref.PersonID, ref.ID

		if _, ok, matchErr := c.Match(t.Context(), &moved, good, at); ok || matchErr == nil {
			t.Errorf("a secret moved to %+v = %t, %v; want an error", ref, ok, matchErr)
		}
	}

	_, sealErr := c.Seal(t.Context(), stepup.TOTPRef{PersonID: "prn-a", ID: "tot-1"}, secret[:10])
	if !errors.Is(sealErr, totp.ErrInvalid) {
		t.Errorf("seal of a short secret = %v, want ErrInvalid", sealErr)
	}

	if _, newErr := totp.New(nil); !errors.Is(newErr, totp.ErrInvalid) {
		t.Errorf("New(nil) = %v, want ErrInvalid", newErr)
	}
}
