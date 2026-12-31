package stack_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/pulumijournal"
	"opendustpan.org/opendustpan/pkg/stack"
)

// textReplayer is a JournalReplayer that writes a fixed document.
type textReplayer struct{ document string }

// Replay implements stack.JournalReplayer.
func (r textReplayer) Replay(
	_ context.Context, _ func(context.Context) (io.ReadCloser, error), _ [][]byte, out io.Writer,
) error {
	if _, err := io.WriteString(out, r.document); err != nil {
		return fmt.Errorf("write the document: %w", err)
	}

	return nil
}

// TestJournalBuildStoresTheFeatures checks that the checkpoint of a journal
// names the features that the replay gives.
func TestJournalBuildStoresTheFeatures(t *testing.T) {
	t.Parallel()

	f := newBuildFixture(t, newClock(), textReplayer{
		document: `{"version":4,"features":["taint","x-new"],"deployment":{"resources":[]}}`,
	})
	s := f.startJournaled(t)

	if _, err := f.svc.Complete(t.Context(), f.ref, s.Update.ID, s.Token, stack.StatusSucceeded); err != nil {
		t.Fatalf("complete: %v", err)
	}

	cp, err := f.store.CheckpointByUpdate(t.Context(), f.ref, s.Update.ID)
	if err != nil {
		t.Fatalf("read the checkpoint: %v", err)
	}

	if want := []string{"taint", "x-new"}; cp.SchemaVersion != 4 || !slices.Equal(cp.Features, want) {
		t.Errorf("checkpoint has version %d with %q, want 4 with %q", cp.SchemaVersion, cp.Features, want)
	}
}

// TestJournalBuildRefusesABadDocument checks that the server does not trust
// the output of the replay: it stores no checkpoint that a save would refuse.
func TestJournalBuildRefusesABadDocument(t *testing.T) {
	t.Parallel()

	for name, document := range map[string]string{
		"too many features":      `{"version":4,"features":["a"` + strings.Repeat(`,"a"`, 64) + `],"deployment":{"resources":[]}}`,
		"a resource with no urn": `{"version":3,"deployment":{"resources":[{}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newBuildFixture(t, newClock(), textReplayer{document: document})
			s := f.startJournaled(t)

			_, err := f.svc.Complete(t.Context(), f.ref, s.Update.ID, s.Token, stack.StatusSucceeded)
			if !errors.Is(err, stack.ErrInvalidUpdate) {
				t.Errorf("complete: err = %v, want ErrInvalidUpdate", err)
			}

			_, err = f.store.CheckpointByUpdate(t.Context(), f.ref, s.Update.ID)
			if !errors.Is(err, stack.ErrNoState) {
				t.Errorf("read the checkpoint: err = %v, want ErrNoState", err)
			}
		})
	}
}

// TestJournalBuildKeepsByteStringOfTheBase checks that a journaled update that
// changes another resource keeps the feature byteString of the state, while it
// runs and after its end. The entries of the update do not name the feature. The
// base is the save of the update before, or an older one when that update saved
// nothing.
func TestJournalBuildKeepsByteStringOfTheBase(t *testing.T) {
	t.Parallel()

	for name, before := range map[string]func(*testing.T, *buildFixture){
		"after a save":                 func(*testing.T, *buildFixture) {},
		"after an update with no save": endUpdateWithNoSave,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			clk := newClock()
			f := newBuildFixture(t, clk, cliVersionReplayer{inner: pulumijournal.NewReplayer(clk.Now, "")})

			_, err := f.svc.Import(t.Context(), f.ref, "", stack.CheckpointInput{
				Features: []string{"byteString"}, Deployment: baseDeploymentBytes(),
				SchemaVersion: 4, Sequence: 0, Invalid: false,
			})
			if err != nil {
				t.Fatalf("import: %v", err)
			}

			before(t, f)

			s := f.startJournaled(t)

			checkByteStringExport(t, f)

			if _, err := f.svc.Complete(t.Context(), f.ref, s.Update.ID, s.Token, stack.StatusSucceeded); err != nil {
				t.Fatalf("complete: %v", err)
			}

			checkByteStringExport(t, f)
		})
	}
}

// endUpdateWithNoSave runs an update that fails before it saves a checkpoint.
func endUpdateWithNoSave(t *testing.T, f *buildFixture) {
	t.Helper()

	plan := stack.Plan{
		Kind:         stack.KindUpdate,
		DryRun:       false,
		CreatedBy:    "",
		RestoredFrom: 0,
		GitHead:      "",
		GateBasis:    "",
	}

	u, err := f.svc.Create(t.Context(), f.ref, plan)
	if err != nil {
		t.Fatalf("create the update with no save: %v", err)
	}

	s, err := f.svc.Start(t.Context(), f.ref, u.ID)
	if err != nil {
		t.Fatalf("start the update with no save: %v", err)
	}

	if _, err := f.svc.Complete(t.Context(), f.ref, u.ID, s.Token, stack.StatusFailed); err != nil {
		t.Fatalf("end the update with no save: %v", err)
	}
}

// checkByteStringExport fails when the export does not hold the new resource of
// the journal and the feature byteString.
func checkByteStringExport(t *testing.T, f *buildFixture) {
	t.Helper()

	cp, err := f.svc.Export(t.Context(), f.ref)
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	if cp.SchemaVersion != 4 || !slices.Equal(cp.Features, []string{"byteString"}) {
		t.Errorf("export has version %d with %q, want 4 with byteString", cp.SchemaVersion, cp.Features)
	}

	if !strings.Contains(string(cp.Deployment), "::b") {
		t.Errorf("export does not hold the new resource: %s", cp.Deployment)
	}
}
