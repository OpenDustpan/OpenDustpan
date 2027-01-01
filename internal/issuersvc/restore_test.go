package issuersvc_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/issuersvc"
	"opendustpan.org/opendustpan/pkg/profile/profiletest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestRestoreDoesNotSignWithAnEndedKey ends the keys after a backup, for example
// after a leak, and restores that backup. A cloud that still holds the old key
// set must refuse a token that the server signs after the restore. A cloud
// with the key set from before the restore must accept it.
func TestRestoreDoesNotSignWithAnEndedKey(t *testing.T) {
	t.Parallel()

	for _, kind := range storetest.RestoreKinds() {
		t.Run(kind.Name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.createKeys()
			leaked := h.jwks(h.ns)
			oldToken := h.mustLogin()
			restore := storetest.SaveForRestore(t, h.store)

			_, err := h.svc.Rotate(t.Context(), h.admin, h.ns.Name, issuersvc.RotateRequest{
				Reason: "a copy of the database leaked", Emergency: true,
			})
			if err != nil {
				t.Fatalf("emergency rotation: %v", err)
			}

			trusted := h.jwks(h.ns)

			restore(t, kind)

			h.ns, err = h.store.GetNamespace(t.Context(), h.ns.Name)
			if err != nil {
				t.Fatalf("read the namespace: %v", err)
			}

			token := h.mustLogin()

			for _, tc := range []struct {
				name, token string
				keys        []byte
				valid       bool
			}{
				{name: "a new token with the leaked keys", token: token.Value, keys: leaked, valid: false},
				{name: "a new token with the trusted keys", token: token.Value, keys: trusted, valid: true},
				{name: "an old token with the keys after the restore", token: oldToken.Value, keys: h.jwks(h.ns), valid: false},
			} {
				_, err := profiletest.VerifyToken(tc.keys, tc.token, profiletest.Expect{
					Now: h.clock.Now(), Issuer: h.issuer(h.ns), Audience: "sts.amazonaws.com",
				})
				if (err == nil) != tc.valid {
					t.Errorf("%s: verify = %v, want valid %t", tc.name, err, tc.valid)
				}
			}
		})
	}
}
