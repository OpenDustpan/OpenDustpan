package dustpan

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestWireStarterClassesNeedsBothParts proves that a server whose store cannot
// read a classification, or whose claimer cannot take the reader, does not start
// its runner jobs.
func TestWireStarterClassesNeedsBothParts(t *testing.T) {
	t.Parallel()

	reads := defaultSettings()
	reads.namespaceStore = classStore{Store: nil, allClassified: allClassified{}}

	bare := defaultSettings()
	bare.namespaceStore = bareNamespaceStore{Store: nil}

	claimer := job.NewClaimer(nil, nil, nil, nil)

	if err := wireStarterClasses(reads, claimer); err != nil {
		t.Errorf("a store that reads the classification: %v", err)
	}

	if err := wireStarterClasses(bare, claimer); !errors.Is(err, errStoreNoStarterClasses) {
		t.Errorf("a store that does not = %v, want %v", err, errStoreNoStarterClasses)
	}

	other := struct{ job.Claimer }{claimer}
	if err := wireStarterClasses(reads, other); !errors.Is(err, errClaimerNoStarterClasses) {
		t.Errorf("another claimer = %v, want %v", err, errClaimerNoStarterClasses)
	}
}
