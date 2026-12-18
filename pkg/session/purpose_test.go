package session_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// TestPurposeKey is the hostile table of the purpose keys. The purpose of
// the tests only lets the cases of another purpose of the same parent run.
func TestPurposeKey(t *testing.T) {
	t.Parallel()

	payload := []byte("plugin/resource-aws/6.0.0/linux-amd64")

	keys := func(t *testing.T, h sessiontest.RingHarness, p session.Purpose) (session.PurposeKey, session.PurposeKey) {
		t.Helper()

		s, err := h.Ring.PurposeKeys().SigningKey(t.Context(), p)
		ok(t, err)

		v, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), p, s.KeyID())
		ok(t, err)

		return s, v
	}

	t.Run("AMACOfTheTestPurposeDoesNotVerifyAsThePluginPurpose", func(t *testing.T) {
		t.Parallel()

		h := sessiontest.NewRingHarness(t)
		test, _ := keys(t, h, session.PurposeTestOnly)
		_, plugin := keys(t, h, session.PurposePluginDownloadURL)

		is(t, plugin.Verify(payload, test.MAC(payload)), session.ErrPurposeMAC)
	})

	t.Run("AMACOfThePluginPurposeDoesNotVerifyAsTheTestPurpose", func(t *testing.T) {
		t.Parallel()

		h := sessiontest.NewRingHarness(t)
		plugin, _ := keys(t, h, session.PurposePluginDownloadURL)
		_, test := keys(t, h, session.PurposeTestOnly)

		is(t, test.Verify(payload, plugin.MAC(payload)), session.ErrPurposeMAC)
	})

	t.Run("ThePurposesHaveDifferentKeys", func(t *testing.T) {
		t.Parallel()

		h := sessiontest.NewRingHarness(t)
		plugin, _ := keys(t, h, session.PurposePluginDownloadURL)
		test, _ := keys(t, h, session.PurposeTestOnly)

		if bytes.Equal(plugin.MAC(payload), test.MAC(payload)) {
			t.Fatal("two purposes give the same MAC")
		}
	})

	t.Run("TheZeroPurposeAndTheZeroKey", func(t *testing.T) {
		t.Parallel()

		h := sessiontest.NewRingHarness(t)

		_, err := h.Ring.PurposeKeys().SigningKey(t.Context(), session.Purpose{})
		is(t, err, session.ErrInvalid)

		var zero session.PurposeKey
		if zero.MAC(payload) != nil {
			t.Fatal("the zero key gives a MAC")
		}

		is(t, zero.Verify(payload, make([]byte, 32)), session.ErrPurposeMAC)
	})

	t.Run("AMACOf31Or33Bytes", func(t *testing.T) {
		t.Parallel()

		h := sessiontest.NewRingHarness(t)
		s, v := keys(t, h, session.PurposePluginDownloadURL)
		mac := s.MAC(payload)

		is(t, v.Verify(payload, mac[:31]), session.ErrPurposeMAC)
		is(t, v.Verify(payload, append(mac, 1)), session.ErrPurposeMAC)
		ok(t, v.Verify(payload, mac))
	})

	t.Run("ARetiredOrUnknownParent", func(t *testing.T) {
		t.Parallel()

		h := sessiontest.NewRingHarness(t)
		s, _ := keys(t, h, session.PurposePluginDownloadURL)
		h.Rotate(t, true)

		for _, id := range []string{s.KeyID(), "sk-bbbbbbbbbbbbbbbbbbbb"} {
			_, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), session.PurposePluginDownloadURL, id)
			is(t, err, session.ErrPurposeKeyUnknown)
		}
	})

	t.Run("NoKeyInAFormat", func(t *testing.T) {
		t.Parallel()

		h := sessiontest.NewRingHarness(t)
		s, _ := keys(t, h, session.PurposeTestOnly)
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
