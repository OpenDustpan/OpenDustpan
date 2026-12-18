package sessionkeysvc_test

import (
	"bytes"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestPurposeKey is the hostile table of the purpose keys. The purpose of
// the tests only lets the cases of another purpose of the same parent run.
func TestPurposeKey(t *testing.T) {
	t.Parallel()

	payload := []byte("plugin/resource-aws/6.0.0/linux-amd64")

	keys := func(t *testing.T, h sessionkeytest.RingHarness, p sessionkeysvc.Purpose) (sessionkeysvc.PurposeKey, sessionkeysvc.PurposeKey) {
		t.Helper()

		s, err := h.Ring.PurposeKeys().SigningKey(t.Context(), p)
		ok(t, err)

		v, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), p, s.KeyID())
		ok(t, err)

		return s, v
	}

	t.Run("AMACOfTheTestPurposeDoesNotVerifyAsThePluginPurpose", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		test, _ := keys(t, h, sessionkeysvc.PurposeTestOnly())
		_, plugin := keys(t, h, sessionkeysvc.PurposePluginDownloadURL())

		is(t, plugin.Verify(payload, test.MAC(payload)), session.ErrPurposeMAC)
	})

	t.Run("AMACOfThePluginPurposeDoesNotVerifyAsTheTestPurpose", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		plugin, _ := keys(t, h, sessionkeysvc.PurposePluginDownloadURL())
		_, test := keys(t, h, sessionkeysvc.PurposeTestOnly())

		is(t, test.Verify(payload, plugin.MAC(payload)), session.ErrPurposeMAC)
	})

	t.Run("ThePurposesHaveDifferentKeys", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		plugin, _ := keys(t, h, sessionkeysvc.PurposePluginDownloadURL())
		test, _ := keys(t, h, sessionkeysvc.PurposeTestOnly())

		if bytes.Equal(plugin.MAC(payload), test.MAC(payload)) {
			t.Fatal("two purposes give the same MAC")
		}
	})

	t.Run("TheZeroPurposeAndTheZeroKey", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)

		_, err := h.Ring.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.Purpose{})
		is(t, err, session.ErrInvalid)

		var zero sessionkeysvc.PurposeKey
		if zero.MAC(payload) != nil {
			t.Fatal("the zero key gives a MAC")
		}

		is(t, zero.Verify(payload, make([]byte, 32)), session.ErrPurposeMAC)
		// The zero key gives a nil MAC, and an empty MAC has the same
		// length: only the check of the lengths refuses it.
		is(t, zero.Verify(payload, nil), session.ErrPurposeMAC)
		is(t, zero.Verify(payload, []byte{}), session.ErrPurposeMAC)
	})

	t.Run("AMACOf31Or33Bytes", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		s, v := keys(t, h, sessionkeysvc.PurposePluginDownloadURL())
		mac := s.MAC(payload)

		is(t, v.Verify(payload, mac[:31]), session.ErrPurposeMAC)
		is(t, v.Verify(payload, append(mac, 1)), session.ErrPurposeMAC)
		ok(t, v.Verify(payload, mac))
	})

	t.Run("ARetiredOrUnknownParent", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		s, _ := keys(t, h, sessionkeysvc.PurposePluginDownloadURL())
		h.Rotate(t, true)

		for _, id := range []string{s.KeyID(), "sk-bbbbbbbbbbbbbbbbbbbb"} {
			_, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), id)
			is(t, err, session.ErrPurposeKeyUnknown)
		}
	})

	t.Run("NoKeyInAFormat", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		s, _ := keys(t, h, sessionkeysvc.PurposeTestOnly())
		want := "purpose key opendustpan test-only v1 " + s.KeyID()

		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%d"} {
			if got := fmt.Sprintf(verb, s); got != want {
				t.Fatalf("%s = %q, want %q", verb, got, want)
			}
		}

		noKeyMaterial(t, h, fmt.Sprintf("%v %+v %#v %x", s, s, s, s))

		if !strings.HasPrefix(s.LogValue().String(), "[purpose=opendustpan test-only v1 key_id=") {
			t.Fatalf("LogValue = %s", s.LogValue())
		}
	})
}

// TestPurposeKeyDerivation recomputes the key and the MAC of a purpose from
// the stored version, as the format says: HKDF-SHA-256 of the version with the
// label as the info and no salt, and an HMAC-SHA-256 over the label, a zero
// byte, the key ID, a zero byte and the payload. Each part fails alone when
// the code leaves it out.
func TestPurposeKeyDerivation(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	payload := []byte("plugin/resource-aws/6.0.0/linux-amd64")

	k, err := h.Ring.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL())
	ok(t, err)

	w := h.Store.Raw()[0]

	version, err := h.Wrapper.Unwrap(t.Context(), w.Ciphertext, []byte("session-key\x00"+w.ID))
	ok(t, err)

	key, err := hkdf.Key(sha256.New, version, nil, sessionkeysvc.PurposePluginDownloadURL().String(), 32)
	ok(t, err)

	m := hmac.New(sha256.New, key)
	m.Write([]byte(sessionkeysvc.PurposePluginDownloadURL().String() + "\x00" + k.KeyID() + "\x00"))
	m.Write(payload)

	if !bytes.Equal(k.MAC(payload), m.Sum(nil)) {
		t.Fatal("the MAC is not HMAC-SHA-256(HKDF(version, label), label 0 key ID 0 payload)")
	}
}

// TestPurposeLabelForm proves that the check of the form of a label refuses
// a label outside it, with no other check in the way.
func TestPurposeLabelForm(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)

	_, err := h.Ring.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.PurposeBadLabel())
	is(t, err, session.ErrInvalid)
}
