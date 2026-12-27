package codec_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestProviderConfigRowRefusesABadProxyList proves that a stored proxy list that
// is not a list of CIDR ranges fails the read of the provider. The server never
// uses a part of the list.
func TestProviderConfigRowRefusesABadProxyList(t *testing.T) {
	t.Parallel()

	var p session.ProviderConfig

	p.ID, p.Mode = "iap", session.ModeHeader

	row, err := codec.ToProviderConfigRow(p)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	if row.HeaderTrustedProxies != "[]" {
		t.Fatalf("encoded empty list = %q, want []", row.HeaderTrustedProxies)
	}

	for _, text := range []string{
		"", "10.0.0.5/32", `["10.0.0.5"]`, `["10.0.0.5/32","proxy.example"]`, `["10.0.0.5/33"]`, `[1]`,
	} {
		row.HeaderTrustedProxies = text

		_, err := codec.FromProviderConfigRow(row)
		if err == nil || !strings.Contains(err.Error(), "decode the trusted proxies of sign-in provider iap") {
			t.Errorf("decode %q = %v, want an error about the trusted proxies", text, err)
		}
	}
}
