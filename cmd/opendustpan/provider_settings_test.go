package main

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/egress/providernet"
	"opendustpan.org/opendustpan/pkg/egress"
)

// TestCheckProviderSettings proves that a static value of the profile
// provider settings that does not parse stops the start, and that the
// message names the flag and never holds the value.
func TestCheckProviderSettings(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		want     error
		name     string
		networks string
		cas      string
	}{
		{nil, "empty", "", ""},
		{nil, "listed host", "vault.internal:8200=ns-team", ""},
		{egress.ErrProviderNetwork, "loopback", "127.0.0.1:8200=*", ""},
		{egress.ErrProviderNetwork, "link-local range", "169.254.0.0/16=*", ""},
		{egress.ErrProviderNetwork, "every address", "0.0.0.0/0=*", ""},
		{providernet.ErrCACertificates, "not a bundle", "", "secret-marker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkProviderSettings(tc.networks, tc.cas)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("checkProviderSettings = %v, want %v", err, tc.want)
			}

			if err != nil && (strings.Contains(err.Error(), "secret-marker") ||
				!strings.Contains(err.Error(), "--profile-")) {
				t.Error("the message holds the value or does not name the flag")
			}
		})
	}
}
