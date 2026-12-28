package dustpan

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pulumijournal"
	"opendustpan.org/opendustpan/pkg/stack"
)

// journalRowsStore is an update store that also holds the journal rows. The
// test calls none of its methods.
type journalRowsStore struct {
	stack.UpdateStore
	stack.JournalStore
}

// TestJournalWriterReturnsConstructorError gives journalWriter a store with
// the journal rows but no blob store, so that stack.NewJournalEntries
// refuses its arguments. journalWriter must return that error and no writer.
func TestJournalWriterReturnsConstructorError(t *testing.T) {
	t.Parallel()

	cfg := defaultSettings()
	cfg.updateStore = journalRowsStore{UpdateStore: nil, JournalStore: nil}

	journal, err := journalWriter(cfg)
	if !errors.Is(err, stack.ErrMissingDependency) {
		t.Fatalf("journalWriter error = %v, want ErrMissingDependency", err)
	}

	if !strings.Contains(err.Error(), "journal writer") {
		t.Fatalf("journalWriter error = %q, want it to name the journal writer", err)
	}

	if journal != nil {
		t.Fatalf("journalWriter returned a writer with the error: %+v", journal)
	}
}

// TestReplayerTakesTheFeaturesOfTheBase checks that the replayer of the server
// still takes the features of the base after it took the CLI version, as the
// build of a journaled update calls them.
func TestReplayerTakesTheFeaturesOfTheBase(t *testing.T) {
	t.Parallel()

	var replayer stack.JournalReplayer = cliVersionReplayer{inner: pulumijournal.NewReplayer(time.Now, "")}

	versioned, ok := replayer.(interface {
		WithCLIVersion(version string) struct{ stack.JournalReplayer }
	})
	if !ok {
		t.Fatal("the replayer does not take the CLI version")
	}

	featured, ok := versioned.WithCLIVersion("v3.268.0").JournalReplayer.(interface {
		WithBaseFeatures(features []string) struct{ stack.JournalReplayer }
	})
	if !ok {
		t.Fatal("the replayer does not take the features of the base")
	}

	open := func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(
			strings.NewReader(`{"resources":[{"urn":"urn:pulumi:dev::app::a:b:C::d","type":"a:b:C"}]}`),
		), nil
	}

	var out bytes.Buffer

	err := featured.WithBaseFeatures([]string{"byteString"}).
		Replay(t.Context(), open, [][]byte{[]byte(`{"entries":[]}`)}, &out)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}

	for _, want := range []string{`"byteString"`, `"v3.268.0"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output does not hold %s: %s", want, out.String())
		}
	}
}
