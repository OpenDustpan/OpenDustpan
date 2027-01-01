package sessionkeytest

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

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/pkg/session"
)

// RunPurposeKeys runs the conformance suite of the sessionkeysvc.PurposeKeys of a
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

// purposePayload returns the payload of the MACs of the cases.
func purposePayload() []byte {
	return []byte("plugin/resource-aws/6.0.0/linux-amd64")
}

// signingKey returns the signing key of the sessionkeysvc.PurposePluginDownloadURL() purpose.
func signingKey(t *testing.T, h RingHarness) sessionkeysvc.PurposeKey {
	t.Helper()

	k, err := h.Ring.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL())
	wantOK(t, err)

	return k
}

// verifyingKey returns the verifying key of the sessionkeysvc.PurposePluginDownloadURL() purpose of id.
func verifyingKey(t *testing.T, h RingHarness, id string) sessionkeysvc.PurposeKey {
	t.Helper()

	k, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), id)
	wantOK(t, err)

	return k
}

func purposeCases() map[string]func(t *testing.T, h RingHarness) {
	return map[string]func(t *testing.T, h RingHarness){
		"SignThenVerify": purposeSignThenVerify,
		"VerifyWithAnEarlierVersionThatIsNotRetired":         purposeVerifyWithAnEarlierVersionThatIsNotRetired,
		"SigningKeyNamesTheVersionThatSeals":                 purposeSigningKeyNamesTheVersionThatSeals,
		"AMACOfAnotherPurposeDoesNotVerify":                  purposeAMACOfAnotherPurposeDoesNotVerify,
		"ARetiredKeyIDIsUnknown":                             purposeARetiredKeyIDIsUnknown,
		"AnUnknownKeyIDIsUnknown":                            purposeAnUnknownKeyIDIsUnknown,
		"AKeyIDOutsideTheFormIsInvalid":                      purposeAKeyIDOutsideTheFormIsInvalid,
		"TheZeroPurposeIsInvalid":                            purposeTheZeroPurposeIsInvalid,
		"NoFunctionMakesAPurposeFromAString":                 purposeNoFunctionMakesAPurposeFromAString,
		"AValueThatTheVersionSealedDoesNotVerifyAsAMAC":      purposeAValueThatTheVersionSealedDoesNotVerifyAsAMAC,
		"ASealedCookieDoesNotVerifyAsAMAC":                   purposeASealedCookieDoesNotVerifyAsAMAC,
		"NoSealingVersionIsNoSealingKey":                     purposeNoSealingVersionIsNoSealingKey,
		"AMACOf31Or33BytesDoesNotVerify":                     purposeAMACOf31Or33BytesDoesNotVerify,
		"ThePurposeKeysDifferFromEachOtherAndFromTheVersion": purposeThePurposeKeysDifferFromEachOtherAndFromTheVersion,
		"EachLabelMatchesItsFormAndIsNoCookieName":           purposeEachLabelMatchesItsFormAndIsNoCookieName,
		"TheDeclaredLabelsAreTheCatalog":                     purposeTheDeclaredLabelsAreTheCatalog,
		"TheKeysOfTwoPurposesOfOneVersionDiffer":             purposeTheKeysOfTwoPurposesOfOneVersionDiffer,
		"NoExportedTypeOrMethodGivesKeyBytes":                purposeNoExportedTypeOrMethodGivesKeyBytes,
		"SealToRetireIsMaxLengthBound":                       purposeSealToRetireIsMaxLengthBound,
		"AKeyIsRedactedInEachFormat":                         purposeAKeyIsRedactedInEachFormat,
		"AnErrorHoldsNoPartOfTheKeyOrTheMAC":                 purposeAnErrorHoldsNoPartOfTheKeyOrTheMAC,
	}
}

func purposeSignThenVerify(t *testing.T, h RingHarness) {
	t.Helper()

	k := signingKey(t, h)
	wantOK(t, verifyingKey(t, h, k.KeyID()).Verify(purposePayload(), k.MAC(purposePayload())))
}

func purposeVerifyWithAnEarlierVersionThatIsNotRetired(t *testing.T, h RingHarness) {
	t.Helper()

	k := signingKey(t, h)
	mac := k.MAC(purposePayload())

	h.Rotate(t, false)
	h.Advance(t, session.KeySealDelay)

	wantOK(t, verifyingKey(t, h, k.KeyID()).Verify(purposePayload(), mac))
}

func purposeSigningKeyNamesTheVersionThatSeals(t *testing.T, h RingHarness) {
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
}

func purposeAMACOfAnotherPurposeDoesNotVerify(t *testing.T, h RingHarness) {
	t.Helper()

	k := signingKey(t, h)

	// A MAC with the same key and no label in the input stands for
	// a MAC of another purpose of the same parent.
	for _, other := range [][]byte{
		k.MAC(append([]byte("opendustpan other-purpose v1\x00"+k.KeyID()+"\x00"), purposePayload()...)),
		k.MAC(append([]byte("x"), purposePayload()...)),
	} {
		wantIs(t, verifyingKey(t, h, k.KeyID()).Verify(purposePayload(), other), session.ErrPurposeMAC)
	}
}

func purposeARetiredKeyIDIsUnknown(t *testing.T, h RingHarness) {
	t.Helper()

	k := signingKey(t, h)
	h.Rotate(t, true)

	_, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), k.KeyID())
	wantIs(t, err, session.ErrPurposeKeyUnknown)
}

func purposeAnUnknownKeyIDIsUnknown(t *testing.T, h RingHarness) {
	t.Helper()

	_, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), unknownID)
	wantIs(t, err, session.ErrPurposeKeyUnknown)
}

func purposeAKeyIDOutsideTheFormIsInvalid(t *testing.T, h RingHarness) {
	t.Helper()

	before := h.Store.Lists()

	for _, id := range []string{"", "sk-AAAA", "sk-aaaaaaaaaaaaaaaaaaa", unknownID + "a", "pk-aaaaaaaaaaaaaaaaaaaa"} {
		_, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), id)
		wantIs(t, err, session.ErrInvalid)
	}

	if h.Store.Lists() != before {
		t.Fatal("a key ID outside the form reloaded the ring")
	}
}

func purposeTheZeroPurposeIsInvalid(t *testing.T, h RingHarness) {
	t.Helper()

	_, err := h.Ring.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.Purpose{})
	wantIs(t, err, session.ErrInvalid)

	_, err = h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.Purpose{}, signingKey(t, h).KeyID())
	wantIs(t, err, session.ErrInvalid)
}

func purposeNoFunctionMakesAPurposeFromAString(t *testing.T, _ RingHarness) {
	t.Helper()

	typ := reflect.TypeFor[sessionkeysvc.Purpose]()
	for f := range typ.Fields() {
		if ast.IsExported(f.Name) {
			t.Fatalf("Purpose has the exported field %s", f.Name)
		}
	}

	if typ.Kind() != reflect.Struct {
		t.Fatal("Purpose is not a struct, so a conversion from a string can make one")
	}
}

func purposeAValueThatTheVersionSealedDoesNotVerifyAsAMAC(t *testing.T, h RingHarness) {
	t.Helper()

	v, err := sealNow(t, h)
	wantOK(t, err)

	sealed, err := base64.RawURLEncoding.DecodeString(bodyOf(v))
	wantOK(t, err)

	if len(sealed) < 32 {
		t.Fatalf("sealed value of %d bytes, want 32 or more", len(sealed))
	}

	k := verifyingKey(t, h, keyIDOf(v))
	n := len(sealed) - 16
	wantIs(t, k.Verify(sealed[:n], sealed[n:]), session.ErrPurposeMAC)
	wantIs(t, k.Verify(sealed[:len(sealed)-32], sealed[len(sealed)-32:]), session.ErrPurposeMAC)
}

func purposeASealedCookieDoesNotVerifyAsAMAC(t *testing.T, h RingHarness) {
	t.Helper()

	v, err := sealNow(t, h)
	wantOK(t, err)

	k := verifyingKey(t, h, keyIDOf(v))
	body := []byte(v)
	wantIs(t, k.Verify(body[:len(body)-32], body[len(body)-32:]), session.ErrPurposeMAC)
}

func purposeNoSealingVersionIsNoSealingKey(t *testing.T, h RingHarness) {
	t.Helper()

	store := NewMemKeyStore()
	future := wrapped(h.Clock.Now().Add(time.Hour))
	future.CreatedAt = h.Clock.Now()

	key := make([]byte, 32)

	c, err := h.Wrapper.Wrap(t.Context(), key, []byte("session-key\x00"+future.ID))
	wantOK(t, err)

	future.Ciphertext, future.WrapperID = c, h.Wrapper.ID()
	store.Put(future)

	r, err := sessionkeysvc.NewRing(t.Context(), sessionkeysvc.RingConfig{
		Store: store, Wrapper: h.Wrapper, Clock: h.Clock.Now, Setting: defaultSetting,
		Logger: discardLogger(), SealCountLimit: 0,
	})
	wantOK(t, err)

	_, err = r.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL())
	wantIs(t, err, session.ErrNoSealingKey)

	_, err = r.Sealer().SealAccess(t.Context(), sampleAccess(h.Clock.Now()))
	wantIs(t, err, session.ErrNoSealingKey)

	_, err = r.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposePluginDownloadURL(), future.ID)
	wantOK(t, err)
}

func purposeAMACOf31Or33BytesDoesNotVerify(t *testing.T, h RingHarness) {
	t.Helper()

	k := signingKey(t, h)
	mac := k.MAC(purposePayload())
	v := verifyingKey(t, h, k.KeyID())

	if len(mac) != 32 {
		t.Fatalf("MAC of %d bytes, want 32", len(mac))
	}

	wantIs(t, v.Verify(purposePayload(), mac[:31]), session.ErrPurposeMAC)
	wantIs(t, v.Verify(purposePayload(), append(mac, 0)), session.ErrPurposeMAC)
	wantIs(t, v.Verify(purposePayload(), nil), session.ErrPurposeMAC)
}

func purposeThePurposeKeysDifferFromEachOtherAndFromTheVersion(t *testing.T, h RingHarness) {
	t.Helper()

	p := h.PlantKey(t)
	k := verifyingKey(t, h, p.ID)

	// The MAC of the planted version itself, with the input of the
	// purpose, must differ from the MAC of the purpose key.
	raw := p.rawMAC(
		append([]byte(sessionkeysvc.PurposePluginDownloadURL().String()+"\x00"+p.ID+"\x00"), purposePayload()...),
	)
	if bytes.Equal(raw, k.MAC(purposePayload())) {
		t.Fatal("the purpose key equals its version")
	}

	signed := signingKey(t, h)
	if signed.KeyID() != p.ID || !bytes.Equal(signed.MAC(purposePayload()), k.MAC(purposePayload())) {
		t.Fatal("the signing and the verifying key of one version differ")
	}
}

func purposeEachLabelMatchesItsFormAndIsNoCookieName(t *testing.T, _ RingHarness) {
	t.Helper()

	form := regexp.MustCompile(`^opendustpan [a-z][a-z0-9-]{2,40} v[1-9]\d*$`)
	names := []string{
		session.AccessCookie, session.RefreshCookie, session.SignInRequestCookie, session.PendingCookie,
		signinchallenge.Cookie, session.ForgeCookiePrefix, "dpop-nonce",
	}
	seen := map[string]bool{}

	for _, p := range sessionkeysvc.Purposes() {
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
}

// purposeTheDeclaredLabelsAreTheCatalog checks the labels against the
// catalog of purpose keys of the security model. A new label needs a new row
// there.
func purposeTheDeclaredLabelsAreTheCatalog(t *testing.T, _ RingHarness) {
	t.Helper()

	want := []string{"opendustpan plugin-download-url v1", "opendustpan registry-file-url v1"}

	got := sessionkeysvc.Purposes()
	if len(got) != len(want) {
		t.Fatalf("Purposes = %v, want %v", got, want)
	}

	for i := range want {
		if got[i].String() != want[i] {
			t.Fatalf("Purposes = %v, want %v", got, want)
		}
	}
}

// purposeTheKeysOfTwoPurposesOfOneVersionDiffer checks that a MAC of one
// purpose does not verify as a MAC of the other purpose of the same version.
func purposeTheKeysOfTwoPurposesOfOneVersionDiffer(t *testing.T, h RingHarness) {
	t.Helper()

	plugin := signingKey(t, h)

	files, err := h.Ring.PurposeKeys().SigningKey(t.Context(), sessionkeysvc.PurposeRegistryFileURL())
	wantOK(t, err)

	if files.KeyID() != plugin.KeyID() {
		t.Fatalf("the two signing keys name %s and %s, want one version", files.KeyID(), plugin.KeyID())
	}

	wantIs(t, verifyingKey(t, h, plugin.KeyID()).Verify(purposePayload(), files.MAC(purposePayload())),
		session.ErrPurposeMAC)

	other, err := h.Ring.PurposeKeys().VerifyingKey(t.Context(), sessionkeysvc.PurposeRegistryFileURL(), plugin.KeyID())
	wantOK(t, err)
	wantIs(t, other.Verify(purposePayload(), plugin.MAC(purposePayload())), session.ErrPurposeMAC)
}

func purposeNoExportedTypeOrMethodGivesKeyBytes(t *testing.T, h RingHarness) {
	t.Helper()

	for _, typ := range []reflect.Type{
		reflect.TypeFor[sessionkeysvc.PurposeKey](), reflect.TypeFor[sessionkeysvc.Purpose](),
		reflect.TypeOf(h.Ring), reflect.TypeOf(h.Ring.PurposeKeys()),
		reflect.TypeFor[sessionkeysvc.RingStatus](), reflect.TypeFor[sessionkeysvc.KeyStatus](),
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
}

func purposeSealToRetireIsMaxLengthBound(t *testing.T, h RingHarness) {
	t.Helper()

	if got := h.Ring.PurposeKeys().SealToRetire(); got != session.MaxLengthBound {
		t.Fatalf("SealToRetire = %v, want %v", got, session.MaxLengthBound)
	}

	st, err := h.Ring.Status(t.Context())
	wantOK(t, err)

	if st.Rotation.SealToRetire != session.MaxLengthBound {
		t.Fatalf("Status SealToRetire = %v", st.Rotation.SealToRetire)
	}
}

func purposeAKeyIsRedactedInEachFormat(t *testing.T, h RingHarness) {
	t.Helper()

	k := signingKey(t, h)
	want := "purpose key " + sessionkeysvc.PurposePluginDownloadURL().String() + " " + k.KeyID()

	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%d", "%q"} {
		if got := fmt.Sprintf(verb, k); got != want {
			t.Fatalf("%s of a purpose key = %q, want %q", verb, got, want)
		}
	}

	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("key", slog.Any("key", k))

	wantLog := `"key":{"purpose":"` + sessionkeysvc.PurposePluginDownloadURL().
		String() +
		`","key_id":"` + k.KeyID() + `"}`
	if !strings.Contains(buf.String(), wantLog) {
		t.Fatalf("slog of a purpose key = %s, want %s", buf.String(), wantLog)
	}
}

func purposeAnErrorHoldsNoPartOfTheKeyOrTheMAC(t *testing.T, h RingHarness) {
	t.Helper()

	k := signingKey(t, h)
	mac := k.MAC(purposePayload())

	if len(mac) != 32 {
		t.Fatalf("MAC of %d bytes, want 32", len(mac))
	}

	changed := bytes.Clone(mac)
	changed[0] = mac[0] ^ 0xff

	err := verifyingKey(t, h, k.KeyID()).Verify(purposePayload(), changed)
	if err == nil {
		t.Fatal("Verify of a changed MAC = nil, want ErrPurposeMAC")
	}

	wantIs(t, err, session.ErrPurposeMAC)

	for _, part := range []string{hex.EncodeToString(mac[1:9]), base64.RawURLEncoding.EncodeToString(mac[1:9])} {
		if strings.Contains(err.Error(), part) {
			t.Fatalf("error %q holds a part of the MAC", err)
		}
	}
}
