package postgres

import (
	"crypto/tls"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func TestPoolTLSUsesPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, hosts, mode string
		keys              []string
		first, second     uint16
	}{
		{"default", "db.example", "verify-full", nil, tls.VersionTLS13, 0},
		{"key", "db.example", "verify-full", []string{"db.example:5432"}, tls.VersionTLS12, 0},
		{"case", "DB.example", "verify-full", []string{"db.example:5432"}, tls.VersionTLS12, 0},
		{"second only", "one.example,two.example", "verify-full", []string{"two.example:5432"}, tls.VersionTLS13, tls.VersionTLS12},
		{"plain fallback", "db.example", "prefer", nil, tls.VersionTLS13, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, _, err := poolConfig("postgres://" + tc.hosts + "/app?sslmode=" + tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			policy, err := tlspolicy.New(false, tc.keys)
			if err != nil {
				t.Fatal(err)
			}

			s := new(Store)
			s.applyOptions(cfg, []Option{WithTLSPolicy(policy)})
			conn := cfg.ConnConfig
			if conn.TLSConfig == nil || conn.TLSConfig.MinVersion != tc.first {
				t.Fatalf("want minimum %s on first host", tls.VersionName(tc.first))
			}
			checkFallback(t, conn.Fallbacks, tc.second, tc.mode)
		})
	}
}

func checkFallback(t *testing.T, hosts []*pgconn.FallbackConfig, version uint16, mode string) {
	t.Helper()
	if version != 0 &&
		(len(hosts) != 1 || hosts[0].TLSConfig == nil || hosts[0].TLSConfig.MinVersion != version) {
		t.Fatalf("want minimum %s on second host", tls.VersionName(version))
	}
	if mode == "prefer" && (len(hosts) != 1 || hosts[0].TLSConfig != nil) {
		t.Fatal("missing plain fallback")
	}
}
