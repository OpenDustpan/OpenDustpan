package sqlitetest_test

import (
	"testing"

	"go.uber.org/goleak"

	"opendustpan.org/opendustpan/internal/sqlitetest"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(sqlitetest.Main{Tests: m})
}
