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
// runs and after its end. The entries of the update do not name the feature.
func TestJournalBuildKeepsByteStringOfTheBase(t *testing.T) {
	t.Parallel()

	clk := newClock()
	f := newBuildFixture(t, clk, cliVersionReplayer{inner: pulumijournal.NewReplayer(clk.Now, "")})
	want := []string{"byteString"}

	_, err := f.svc.Import(t.Context(), f.ref, "", stack.CheckpointInput{
		Features: want, Deployment: baseDeploymentBytes(), SchemaVersion: 4, Sequence: 0, Invalid: false,
	})
	if err != nil {
		t.Fatalf("import: %v", err)
	}

	check := func(when string) {
		t.Helper()

		cp, err := f.svc.Export(t.Context(), f.ref)
		if err != nil {
			t.Fatalf("export %s: %v", when, err)
		}

		if cp.SchemaVersion != 4 || !slices.Equal(cp.Features, want) {
			t.Errorf("export %s has version %d with %q, want 4 with %q", when, cp.SchemaVersion, cp.Features, want)
		}

		if !strings.Contains(string(cp.Deployment), "::b") {
			t.Errorf("export %s does not hold the new resource: %s", when, cp.Deployment)
		}
	}

	s := f.startJournaled(t)

	check("during the update")

	if _, err := f.svc.Complete(t.Context(), f.ref, s.Update.ID, s.Token, stack.StatusSucceeded); err != nil {
		t.Fatalf("complete: %v", err)
	}

	check("after the update")
}
