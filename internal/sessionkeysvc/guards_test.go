package sessionkeysvc_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/session"
)

// plantWrapped stores in a new store a version with the ID id whose wrap
// holds key, and returns the store.
func plantWrapped(t *testing.T, h sessionkeytest.RingHarness, id string, key []byte) *sessionkeytest.MemKeyStore {
	t.Helper()

	wrapped, err := h.Wrapper.Wrap(t.Context(), key, []byte("session-key\x00"+id))
	if err != nil {
		t.Fatalf("Wrap: %v", err)
	}

	now := h.Clock.Now()
	s := sessionkeytest.NewMemKeyStore()
	s.Put(session.WrappedKey{
		CreatedAt: now, SealsFrom: now, SealsUntil: time.Time{}, RetiredAt: time.Time{}, ID: id,
		WrapperID: h.Wrapper.ID(), Ciphertext: wrapped,
	})

	return s
}

// TestStoredVersionGuards sends a hostile stored version straight to the
// unwrap of the ring, as if the store had not checked it.
func TestStoredVersionGuards(t *testing.T) {
	t.Parallel()

	t.Run("AVersionOf16BytesStopsTheStart", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		s := plantWrapped(t, h, ident.NewID(session.KeyIDPrefix), bytes.Repeat([]byte{7}, 16))

		_, err := sessionkeysvc.NewRing(t.Context(), config(s, h.Wrapper, h.Clock))
		is(t, err, sessionkeysvc.ErrKeyUnwrap)
	})

	t.Run("AStoredIDOutsideTheFormStopsTheStart", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		s := plantWrapped(t, h, "sk-bad'id\nx", bytes.Repeat([]byte{7}, 32))

		_, err := sessionkeysvc.NewRing(t.Context(), config(s, h.Wrapper, h.Clock))
		is(t, err, sessionkeysvc.ErrKeyUnwrap)

		if strings.Contains(err.Error(), "\n") {
			t.Fatalf("the error holds a line break: %q", err.Error())
		}
	})

	t.Run("EachVersionIs32RandomBytes", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		h.Rotate(t, false)
		h.Rotate(t, false)

		seen := map[string]bool{}

		for _, w := range h.Store.Raw() {
			key, err := h.Wrapper.Unwrap(t.Context(), w.Ciphertext, []byte("session-key\x00"+w.ID))
			ok(t, err)

			if len(key) != 32 || bytes.Equal(key, make([]byte, 32)) {
				t.Fatalf("version %s has %d bytes or is zero", w.ID, len(key))
			}

			if seen[string(key)] {
				t.Fatalf("version %s repeats an earlier version", w.ID)
			}

			seen[string(key)] = true
		}

		if len(seen) != 3 {
			t.Fatalf("versions = %d, want 3", len(seen))
		}
	})
}

// TestOpeningKeyRefusesAnIDOutsideTheForm sends a key ID outside the form
// straight to the lookup of the ring, as if each caller had not checked it.
func TestOpeningKeyRefusesAnIDOutsideTheForm(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	before := h.Store.Lists()

	for _, id := range []string{"sk-AAAA", "", "sk-aaaaaaaaaaaaaaaaaaaa'", "xx-aaaaaaaaaaaaaaaaaaaa"} {
		if h.Ring.OpeningKeyForTest(t.Context(), id) {
			t.Fatalf("the ring gave a version for %q", id)
		}
	}

	if got := h.Store.Lists() - before; got != 0 {
		t.Fatalf("lists = %d, want 0: an ID outside the form started a reload", got)
	}
}

// TestRotationSettingOutsideItsBounds sends a period outside its bounds
// straight to the ring, as if the setting declaration had not refused it.
func TestRotationSettingOutsideItsBounds(t *testing.T) {
	t.Parallel()

	for _, days := range []int{-1, 0, session.MinKeyRotationDays - 1, session.MaxKeyRotationDays + 1, 1 << 20} {
		t.Run(strconv.Itoa(days), func(t *testing.T) {
			t.Parallel()

			h := sessionkeytest.NewRingHarness(t)
			c := config(h.Store, h.Wrapper, h.Clock)
			c.Setting = func(context.Context) (sessionkeysvc.RotationSetting, error) {
				return sessionkeysvc.RotationSetting{Layer: "database", Days: days}, nil
			}
			c.Logger = slog.New(slog.DiscardHandler)

			r, err := sessionkeysvc.NewRing(t.Context(), c)
			ok(t, err)

			rot := status(t, r).Rotation
			if rot.PeriodDays != session.DefaultKeyRotationDays || rot.PeriodLayer != "default" {
				t.Fatalf("period = %d days from %q, want the default", rot.PeriodDays, rot.PeriodLayer)
			}
		})
	}
}

// TestAHeldVersionPrintsNoKey prints a version that the ring holds with each
// verb, and checks that no text holds its bytes.
func TestAHeldVersionPrintsNoKey(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)

	text, key := h.Ring.HeldKeyTextForTest()
	if len(key) != 32 {
		t.Fatalf("held key = %d bytes, want 32", len(key))
	}

	for _, enc := range []string{
		hex.EncodeToString(key), base64.StdEncoding.EncodeToString(key), base64.RawURLEncoding.EncodeToString(key),
		string(key),
	} {
		if strings.Contains(text, enc) {
			t.Fatalf("the text holds the key: %q", text)
		}
	}
}

// TestForgeConnectionBinding sends Git host token values with a planted key
// straight to the open, so that each of the two checks of the connection
// ID gets a value that only it refuses.
func TestForgeConnectionBinding(t *testing.T) {
	t.Parallel()

	plain := func(h sessionkeytest.RingHarness, conn string) []byte {
		return fmt.Appendf(nil, `{"expiresAt":%d,"connectionID":%q}`, h.Clock.Now().Add(time.Hour).UnixMilli(), conn)
	}

	t.Run("AValueSealedForTheConnectionOpens", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		p := h.PlantKey(t)
		v := p.Seal(session.ForgeCookiePrefix, plain(h, "conn-b"), "conn-b")

		c, err := h.Ring.Sealer().OpenForge(t.Context(), v, "conn-b", h.Clock.Now())
		ok(t, err)

		if c.ConnectionID != "conn-b" {
			t.Fatalf("connection = %q, want conn-b", c.ConnectionID)
		}
	})

	t.Run("NoConnectionInTheAssociatedDataDoesNotOpen", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		p := h.PlantKey(t)
		v := p.Seal(session.ForgeCookiePrefix, plain(h, "conn-b"))

		_, err := h.Ring.Sealer().OpenForge(t.Context(), v, "conn-b", h.Clock.Now())
		is(t, err, session.ErrCookieOpen)
	})

	t.Run("AnotherConnectionInThePlaintextDoesNotOpen", func(t *testing.T) {
		t.Parallel()

		h := sessionkeytest.NewRingHarness(t)
		p := h.PlantKey(t)
		v := p.Seal(session.ForgeCookiePrefix, plain(h, "conn-a"), "conn-b")

		_, err := h.Ring.Sealer().OpenForge(t.Context(), v, "conn-b", h.Clock.Now())
		is(t, err, session.ErrCookieOpen)
	})
}
