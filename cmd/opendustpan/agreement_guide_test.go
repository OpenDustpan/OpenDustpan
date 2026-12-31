package main

import (
	"io/fs"
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestGuideHasTheRepairStatements proves that the guide holds each statement
// that repairs the record of the installation, for both databases. The tests of
// the stores run the same statements on a damaged record.
func TestGuideHasTheRepairStatements(t *testing.T) {
	t.Parallel()

	guide, err := fs.ReadFile(openRepo(t), "docs/guides/several-instances.md")
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	for _, schema := range []string{"", storetest.AgreementGuideSchema} {
		storetest.CheckAgreementGuide(t, string(guide), schema)
	}
}
