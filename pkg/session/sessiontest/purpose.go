package sessiontest

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"go/ast"
	"log/slog"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/session"
)

// RunPurposeKeys runs the conformance suite of the session.PurposeKeys of a
// ring. The factory returns a harness over a new ring.
func RunPurposeKeys(t *testing.T, factory func(t *testing.T) RingHarness) {
	t.Helper()

	for name, fn := range purposeCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fn(t, factory(t))
		})
	}
}

// signingKey returns the signing key of the session.PurposePluginDownloadURL purpose.
func signingKey(t *testing.T, h RingHarness) session.PurposeKey {
	t.Helper()

	k, err := h.Ring.PurposeKeys().SigningKey(t.Context(), session.PurposePluginDownloadURL)
	wantOK(t, err)

	return k
}

// verifyingKey returns the verifying key of the session.PurposePluginDownloadURL purpose of id.
func verifyingKey(t *testing.T, h RingHarness, id string) session.PurposeKey {
	t.Helper()

	k, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), session.PurposePluginDownloadURL, id)
	wantOK(t, err)

	return k
}

//nolint:maintidx,cyclop,gocognit // One map of the cases of the suite, each case a short function.
func purposeCases() map[string]func(t *testing.T, h RingHarness) {
	payload := []byte("session.PurposePluginDownloadURL/resource-aws/6.0.0/linux-amd64")

	return map[string]func(t *testing.T, h RingHarness){
		"SignThenVerify": func(t *testing.T, h RingHarness) {
			t.Helper()

			k := signingKey(t, h)
			wantOK(t, verifyingKey(t, h, k.KeyID()).Verify(payload, k.MAC(payload)))
		},
		"VerifyWithAnEarlierVersionThatIsNotRetired": func(t *testing.T, h RingHarness) {
			t.Helper()

			k := signingKey(t, h)
			mac := k.MAC(payload)

			h.Rotate(t, false)
			h.Advance(t, session.KeySealDelay)

			wantOK(t, verifyingKey(t, h, k.KeyID()).Verify(payload, mac))
		},
		"SigningKeyNamesTheVersionThatSeals": func(t *testing.T, h RingHarness) {
			t.Helper()

			old := signingKey(t, h).KeyID()
			id := h.Rotate(t, false)

			if got := signingKey(t, h).KeyID(); got != old {
				t.Fatalf("SigningKey before the SealsFrom names %s, want %s", got, old)
			}

			h.Advance(t, session.KeySealDelay)

			if got := signingKey(t, h).KeyID(); got != id {
				t.Fatalf("SigningKey names %s, want %s", got, id)
			}

			v, err := sealNow(t, h)
			wantOK(t, err)

			if keyIDOf(v) != id {
				t.Fatalf("the seal and the signing key name other versions: %s and %s", keyIDOf(v), id)
			}
		},
		"AMACOfAnotherPurposeDoesNotVerify": func(t *testing.T, h RingHarness) {
			t.Helper()

			k := signingKey(t, h)

			// A MAC with the same key and no label in the input stands for
			// a MAC of another purpose of the same parent.
			for _, other := range [][]byte{
				k.MAC(append([]byte("opendustpan other-purpose v1\x00"+k.KeyID()+"\x00"), payload...)),
				k.MAC(append([]byte("x"), payload...)),
			} {
				wantIs(t, verifyingKey(t, h, k.KeyID()).Verify(payload, other), session.ErrPurposeMAC)
			}
		},
		"ARetiredKeyIDIsUnknown": func(t *testing.T, h RingHarness) {
			t.Helper()

			k := signingKey(t, h)
			h.Rotate(t, true)

			_, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), session.PurposePluginDownloadURL, k.KeyID())
			wantIs(t, err, session.ErrPurposeKeyUnknown)
		},
		"AnUnknownKeyIDIsUnknown": func(t *testing.T, h RingHarness) {
			t.Helper()

			_, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), session.PurposePluginDownloadURL, unknownID)
			wantIs(t, err, session.ErrPurposeKeyUnknown)
		},
		"AKeyIDOutsideTheFormIsInvalid": func(t *testing.T, h RingHarness) {
			t.Helper()

			before := h.Store.Lists()

			for _, id := range []string{"", "sk-AAAA", "sk-aaaaaaaaaaaaaaaaaaa", unknownID + "a", "pk-aaaaaaaaaaaaaaaaaaaa"} {
				_, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), session.PurposePluginDownloadURL, id)
				wantIs(t, err, session.ErrInvalid)
			}

			if h.Store.Lists() != before {
				t.Fatal("a key ID outside the form reloaded the ring")
			}
		},
		"TheZeroPurposeIsInvalid": func(t *testing.T, h RingHarness) {
			t.Helper()

			_, err := h.Ring.PurposeKeys().SigningKey(t.Context(), session.Purpose{})
			wantIs(t, err, session.ErrInvalid)

			_, err = h.Ring.PurposeKeys().VerifyingKey(t.Context(), session.Purpose{}, signingKey(t, h).KeyID())
			wantIs(t, err, session.ErrInvalid)
		},
		"NoFunctionMakesAPurposeFromAString": func(t *testing.T, _ RingHarness) {
			t.Helper()

			typ := reflect.TypeFor[session.Purpose]()
			for f := range typ.Fields() {
				if ast.IsExported(f.Name) {
					t.Fatalf("Purpose has the exported field %s", f.Name)
				}
			}

			if typ.Kind() != reflect.Struct {
				t.Fatal("Purpose is not a struct, so a conversion from a string can make one")
			}
		},
		"AValueThatTheVersionSealedDoesNotVerifyAsAMAC": func(t *testing.T, h RingHarness) {
			t.Helper()

			v, err := sealNow(t, h)
			wantOK(t, err)

			sealed, err := base64.RawURLEncoding.DecodeString(bodyOf(v))
			wantOK(t, err)

			k := verifyingKey(t, h, keyIDOf(v))
			n := len(sealed) - 16
			wantIs(t, k.Verify(sealed[:n], sealed[n:]), session.ErrPurposeMAC)
			wantIs(t, k.Verify(sealed[:len(sealed)-32], sealed[len(sealed)-32:]), session.ErrPurposeMAC)
		},
		"ASealedCookieDoesNotVerifyAsAMAC": func(t *testing.T, h RingHarness) {
			t.Helper()

			v, err := sealNow(t, h)
			wantOK(t, err)

			k := verifyingKey(t, h, keyIDOf(v))
			body := []byte(v)
			wantIs(t, k.Verify(body[:len(body)-32], body[len(body)-32:]), session.ErrPurposeMAC)
		},
		"NoSealingVersionIsNoSealingKey": func(t *testing.T, h RingHarness) {
			t.Helper()

			store := NewMemKeyStore()
			future := wrapped(h.Clock.Now().Add(time.Hour))
			future.CreatedAt = h.Clock.Now()

			key := make([]byte, 32)

			c, err := h.Wrapper.Wrap(t.Context(), key, []byte("session-key\x00"+future.ID))
			wantOK(t, err)

			future.Ciphertext = c
			store.Put(future)

			r, err := session.NewRing(t.Context(), session.RingConfig{
				Store: store, Wrapper: h.Wrapper, Clock: h.Clock.Now, Setting: defaultSetting,
				Logger: discardLogger(), SealCountLimit: 0,
			})
			wantOK(t, err)

			_, err = r.PurposeKeys().SigningKey(t.Context(), session.PurposePluginDownloadURL)
			wantIs(t, err, session.ErrNoSealingKey)

			_, err = r.Sealer().SealAccess(t.Context(), sampleAccess(h.Clock.Now()))
			wantIs(t, err, session.ErrNoSealingKey)

			_, err = r.PurposeKeys().VerifyingKey(t.Context(), session.PurposePluginDownloadURL, future.ID)
			wantOK(t, err)
		},
		"AMACOf31Or33BytesDoesNotVerify": func(t *testing.T, h RingHarness) {
			t.Helper()

			k := signingKey(t, h)
			mac := k.MAC(payload)
			v := verifyingKey(t, h, k.KeyID())

			wantIs(t, v.Verify(payload, mac[:31]), session.ErrPurposeMAC)
			wantIs(t, v.Verify(payload, append(mac, 0)), session.ErrPurposeMAC)
			wantIs(t, v.Verify(payload, nil), session.ErrPurposeMAC)
		},
		"ThePurposeKeysDifferFromEachOtherAndFromTheVersion": func(t *testing.T, h RingHarness) {
			t.Helper()

			p := h.PlantKey(t)
			k := verifyingKey(t, h, p.ID)

			// The MAC of the planted version itself, with the input of the
			// purpose, must differ from the MAC of the purpose key.
			raw := p.rawMAC(append([]byte(session.PurposePluginDownloadURL.String()+"\x00"+p.ID+"\x00"), payload...))
			if bytes.Equal(raw, k.MAC(payload)) {
				t.Fatal("the purpose key equals its version")
			}

			signed := signingKey(t, h)
			if signed.KeyID() != p.ID || !bytes.Equal(signed.MAC(payload), k.MAC(payload)) {
				t.Fatal("the signing and the verifying key of one version differ")
			}
		},
		"EachLabelMatchesItsFormAndIsNoCookieName": func(t *testing.T, _ RingHarness) {
			t.Helper()

			form := regexp.MustCompile(`^opendustpan [a-z][a-z0-9-]{2,40} v[1-9]\d*$`)
			names := []string{
				session.AccessCookie, session.RefreshCookie, session.SignInRequestCookie, session.PendingCookie,
				session.ForgeCookiePrefix, "dpop-nonce",
			}
			seen := map[string]bool{}

			for _, p := range session.Purposes() {
				label := p.String()
				if !form.MatchString(label) || seen[label] {
					t.Fatalf("label %q is outside its form or declared twice", label)
				}

				for _, n := range names {
					if strings.EqualFold(label, n) {
						t.Fatalf("label %q is a cookie name", label)
					}
				}

				seen[label] = true
			}
		},
		"TheOnlyDeclaredLabelIsThePluginDownloadURL": func(t *testing.T, _ RingHarness) {
			t.Helper()

			got := session.Purposes()
			if len(got) != 1 || got[0].String() != "opendustpan plugin-download-url v1" {
				t.Fatalf("Purposes = %v, want [opendustpan plugin-download-url v1]", got)
			}
		},
		"NoExportedTypeOrMethodGivesKeyBytes": func(t *testing.T, h RingHarness) {
			t.Helper()

			for _, typ := range []reflect.Type{
				reflect.TypeFor[session.PurposeKey](), reflect.TypeFor[session.Purpose](),
				reflect.TypeOf(h.Ring), reflect.TypeOf(h.Ring.PurposeKeys()),
				reflect.TypeFor[session.RingStatus](), reflect.TypeFor[session.KeyStatus](),
			} {
				noBytesInAPI(t, typ)

				if typ.Kind() != reflect.Struct {
					continue
				}

				for f := range typ.Fields() {
					if f.IsExported() && f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.Uint8 {
						t.Errorf("%s.%s is an exported byte slice", typ, f.Name)
					}
				}
			}
		},
		"SealToRetireIsMaxLengthBound": func(t *testing.T, h RingHarness) {
			t.Helper()

			if got := h.Ring.PurposeKeys().SealToRetire(); got != session.MaxLengthBound {
				t.Fatalf("SealToRetire = %v, want %v", got, session.MaxLengthBound)
			}

			st, err := h.Ring.Status(t.Context())
			wantOK(t, err)

			if st.Rotation.SealToRetire != session.MaxLengthBound {
				t.Fatalf("Status SealToRetire = %v", st.Rotation.SealToRetire)
			}
		},
		"AKeyIsRedactedInEachFormat": func(t *testing.T, h RingHarness) {
			t.Helper()

			k := signingKey(t, h)
			want := "purpose key " + session.PurposePluginDownloadURL.String() + " " + k.KeyID()

			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%d", "%q"} {
				if got := fmt.Sprintf(verb, k); got != want {
					t.Fatalf("%s of a purpose key = %q, want %q", verb, got, want)
				}
			}

			var buf bytes.Buffer
			slog.New(slog.NewJSONHandler(&buf, nil)).Info("key", slog.Any("key", k))

			wantLog := `"key":{"purpose":"` + session.PurposePluginDownloadURL.String() + `","key_id":"` + k.KeyID() + `"}`
			if !strings.Contains(buf.String(), wantLog) {
				t.Fatalf("slog of a purpose key = %s, want %s", buf.String(), wantLog)
			}
		},
		"AnErrorHoldsNoPartOfTheKeyOrTheMAC": func(t *testing.T, h RingHarness) {
			t.Helper()

			k := signingKey(t, h)
			mac := k.MAC(payload)

			err := verifyingKey(t, h, k.KeyID()).Verify(payload, append([]byte{0}, mac[1:]...))
			wantIs(t, err, session.ErrPurposeMAC)

			for _, part := range []string{hex.EncodeToString(mac[1:9]), base64.RawURLEncoding.EncodeToString(mac[1:9])} {
				if strings.Contains(err.Error(), part) {
					t.Fatalf("error %q holds a part of the MAC", err)
				}
			}
		},
	}
}
