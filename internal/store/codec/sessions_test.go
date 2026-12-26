package codec_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestProviderConfigRowRefusesABadProxyList proves that a stored proxy list that
// is not a list of CIDR ranges gives a provider that signs nobody in. The server
// never uses a part of the list.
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

		got := codec.FromProviderConfigRow(row)
		if len(got.HeaderTrustedProxies) != 0 ||
			!slices.Equal(got.Unreadable, []string{session.SettingTrustedProxies}) {
			t.Errorf("decode %q = proxies %v, unreadable %v; want no proxy and the proxies unreadable",
				text, got.HeaderTrustedProxies, got.Unreadable)
		}

		if got.Validate() == nil || got.CanSignIn() {
			t.Errorf("decode %q gives a provider that can sign a person in", text)
		}
	}
}
