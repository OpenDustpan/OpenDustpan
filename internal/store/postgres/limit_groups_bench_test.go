package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// BenchmarkLimitGroups measures the group guard of a group change over 10,
// 100 and 1000 access limits, at the scale of storetest.BenchLimitGroups.
func BenchmarkLimitGroups(b *testing.B) {
	base := os.Getenv(envURL)
	if base == "" {
		b.Skipf("set %s to run the PostgreSQL benchmarks", envURL)
	}

	storetest.BenchLimitGroups(b, open(b, base))
}
