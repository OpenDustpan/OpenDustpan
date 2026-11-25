package dustpan

import (
	"context"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/internal/pulumijournal"
	"opendustpan.org/opendustpan/pkg/stack"
)

// cliVersionReplayer presents the replayer of dustpan as the optional CLI
// version port (stack.CLIVersionedReplayer). The journal package cannot name
// the stack port in its method results, so the composition root wraps the
// replayer that NewReplayer built with the empty version: the version comes
// from the update row at the build, not from the constructor at the start.
type cliVersionReplayer struct {
	inner *pulumijournal.Replayer
}

// The compile-time check fails the build when the wrapper stops satisfying
// the CLI version port.
var _ stack.CLIVersionedReplayer = cliVersionReplayer{inner: nil}

// Replay applies the entries of batches to the base checkpoint, like the
// wrapped replayer does.
func (r cliVersionReplayer) Replay(
	ctx context.Context,
	openBase func(context.Context) (io.ReadCloser, error),
	batches [][]byte,
	out io.Writer,
) error {
	return r.inner.Replay(ctx, openBase, batches, out)
}

// WithCLIVersion returns the replay of a wrapped copy of the replayer that
// writes version in the manifest of the checkpoint that it builds. It does
// not change the receiver.
func (r cliVersionReplayer) WithCLIVersion(version string) stack.CLIVersionReplay {
	return stack.CLIVersionReplay{Replayer: cliVersionReplayer{inner: r.inner.WithCLIVersion(version)}}
}

// journalWriter returns the journal writer. It checks each batch with the
// replay verifier before it stores the batch. The update store must also hold
// the journal rows.
func journalWriter(cfg *settings) (*stack.JournalEntries, error) {
	rows, ok := cfg.updateStore.(stack.JournalStore)
	if !ok {
		return nil, fmt.Errorf("%w: journal rows", stack.ErrMissingDependency)
	}

	journal, err := stack.NewJournalEntries(
		cfg.blobStore, rows, pulumijournal.Verifier{}, cfg.maxCheckpointBytes, cfg.stackRefusals,
	)
	if err != nil {
		return nil, fmt.Errorf("journal writer: %w", err)
	}

	return journal, nil
}
