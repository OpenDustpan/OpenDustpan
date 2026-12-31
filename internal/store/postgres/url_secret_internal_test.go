package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/pgtransport"
)

// TestPoolConfigHidesTheURL sends URLs with a wrong part to the pool, as if
// the check of the command had failed. No error holds a part of the URL.
func TestPoolConfigHidesTheURL(t *testing.T) {
	t.Parallel()

	const canary = "canary-7f3a"

	for name, tc := range map[string]struct {
		url  string
		want error
	}{
		"an unclear URL": {
			"postgres://db.example/app/x@" + canary, pgtransport.ErrUnclear,
		},
		"a wrong timeout":   {"postgres://db.example/app?connect_timeout=5=" + canary, ErrFailoverSetting},
		"a wrong duration":  {"postgres://db.example/app?pool_max_conn_lifetime=" + canary, ErrFailoverSetting},
		"a wrong attribute": {"postgres://db.example/app?target_session_attrs=" + canary, ErrFailoverSetting},
		"a wrong schema":    {"postgres://db.example/app?search_path=%22" + canary, errIdentifier},
		"a second = in a parameter": {
			"postgres://db.example/app?application_name=a=" + canary, pgtransport.ErrDriver,
		},
		"a setting that the driver refuses": {
			"postgres://db.example/app?sslmode=" + canary, pgtransport.ErrDriver,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, _, err := poolConfig(tc.url)
			if !errors.Is(err, tc.want) || leakSentinel(err.Error(), canary) != "" {
				t.Fatalf("poolConfig = %v, want %v and no part of the URL", err, tc.want)
			}
		})
	}
}

// leakSentinel answers the form of value that text holds, or "".
func leakSentinel(text, value string) string {
	sum := sha256.Sum256([]byte(value))

	for form, want := range map[string]string{
		"the value":             value,
		"its last 8 characters": value[max(0, len(value)-8):],
		"its SHA-256":           hex.EncodeToString(sum[:]),
	} {
		if strings.Contains(text, want) {
			return form
		}
	}

	return ""
}
