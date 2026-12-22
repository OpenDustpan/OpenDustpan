package postgres

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/pgtransport"
)

// TestPoolConfigHidesTheURL sends URLs that are not clear to the pool, as if
// the check of the command had failed. In the first case, a failover setting
// is wrong too, and its error would show a part of the password.
func TestPoolConfigHidesTheURL(t *testing.T) {
	t.Parallel()

	const canary = "canary-7f3a"

	for name, tc := range map[string]struct {
		url  string
		want error
	}{
		"an unclear URL with a wrong failover setting": {
			"postgres://db.example/app?connect_timeout=x@" + canary, pgtransport.ErrUnclear,
		},
		"a setting that the driver refuses": {
			"postgres://db.example/app?sslmode=" + canary, pgtransport.ErrDriver,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, _, err := poolConfig(tc.url)
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), canary) {
				t.Fatalf("poolConfig = %v, want %v and no part of the URL", err, tc.want)
			}
		})
	}
}
