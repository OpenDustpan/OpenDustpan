package github

import (
	"errors"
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
