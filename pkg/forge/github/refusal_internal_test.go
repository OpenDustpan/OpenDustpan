package github

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/egress/egresshttp"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// TestSignedCallNamesARefusedAddress checks that each signed call of the adapter reports
// an API address that the outbound address rules refuse after the open, as they do when
// its name resolves to another address. The error names no address, and no call
// reaches the server.
func TestSignedCallNamesARefusedAddress(t *testing.T) {
	t.Parallel()

	for name, call := range signedCalls() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newBudgetRig(t, 1)
			f := r.open(t, "12345", "101")

			r.opener.CloseIdleConnections()
			r.opener.client = egresshttp.ClientWith(
				egress.Rules{Allow: nil, LoopbackForTests: false}, egress.NoRedirect, egress.HTTPSOnly,
				egresshttp.Options{TLS: tlspolicy.Policy{}, RootCAs: nil, Resolver: nil},
			)
			t.Cleanup(r.opener.CloseIdleConnections)

			err := call(t.Context(), f)
			if !errors.Is(err, forge.ErrAddressRefused) || !errors.Is(err, forge.ErrInvalid) ||
				errors.Is(err, forge.ErrUnavailable) {
				t.Fatalf("the call = %v, want ErrInvalid and ErrAddressRefused", err)
			}

			if strings.Contains(err.Error(), "127.0.0.1") {
				t.Errorf("the error %q names the address", err)
			}

			if n := r.calls.Load(); n != 0 {
				t.Errorf("%d calls reached the server, want 0", n)
			}
		})
	}
}

// TestSignedCallNamesARedirect checks that a redirect of the Git host is not reported as
// an address that the rules refuse: the Git host answered, and a change of the allowed
// ranges does not help.
func TestSignedCallNamesARedirect(t *testing.T) {
	t.Parallel()

	for name, call := range signedCalls() {
		for _, target := range []string{"https://169.254.169.254/latest", "/elsewhere"} {
			t.Run(name+" to "+target, func(t *testing.T) {
				t.Parallel()

				r := newBudgetRigWith(t, 1, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Location", target)
					w.WriteHeader(http.StatusFound)
				})

				err := call(t.Context(), r.open(t, "12345", "101"))
				wantRedirect(t, name, err)

				if err != nil && strings.Contains(err.Error(), target) {
					t.Errorf("the error %q names the target of the redirect", err)
				}

				if n := r.calls.Load(); n != 1 {
					t.Errorf("%d calls reached the server, want 1", n)
				}
			})
		}
	}
}

// wantRedirect fails the test when err is not the error of a redirect
// for the signed call name. A call that maps
// each status by itself reports the status of the redirect as a Git host that is not
// available.
func wantRedirect(t *testing.T, name string, err error) {
	t.Helper()

	class, text := forge.ErrInvalid, "GitHub answered with a redirect"
	if name == "an installation token" {
		class, text = forge.ErrUnavailable, "GitHub gave the status 302"
	}

	if !errors.Is(err, class) || errors.Is(err, forge.ErrAddressRefused) || !strings.Contains(err.Error(), text) {
		t.Fatalf("the call = %v, want %v with %q", err, class, text)
	}
}
