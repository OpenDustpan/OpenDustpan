package dustpan_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/installation"
)

// TestInstanceNameReplacesTheRowOfAnEarlierStart proves that a server with an
// instance name writes its version row under the name and replaces the row
// that an earlier start with the same name left after a crash. So the rows
// hold one row for the name while the server serves, and none after a clean
// stop.
func TestInstanceNameReplacesTheRowOfAnEarlierStart(t *testing.T) {
	t.Parallel()

	st, blobs, authn := requireServerPorts(t)

	// A fixed start time in the past: the row of this start must be later.
	crashed := installation.Instance{
		StartedAt: time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC), ID: "server-a", BinaryVersion: "v0.2.0",
	}
	if err := st.RegisterInstance(t.Context(), crashed); err != nil {
		t.Fatalf("write the row of the crashed start: %v", err)
	}

	var during []installation.Instance

	reached := make(chan struct{})

	opts := slices.Concat(fullServerOptions(t, st, blobs, authn), []dustpan.Option{
		dustpan.WithListener(openTestListener(t)),
		dustpan.WithInstallationKind(installation.KindProduction),
		dustpan.WithInstallationKindStore(st),
		dustpan.WithVersion("v0.3.0"),
		dustpan.WithInstanceID("ins-test"),
		dustpan.WithInstanceName("server-a"),
		dustpan.WithInstanceStore(st),
		dustpan.WithBeforeServe(func(ctx context.Context) error {
			rows, err := st.ListInstances(ctx)
			if err != nil {
				return err
			}

			during = rows

			close(reached)

			return nil
		}),
	})

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := runServer(ctx, srv)

	waitReached(t, reached)
	cancel()

	if runErr := <-done; runErr != nil {
		t.Fatalf("Run = %v, want nil", runErr)
	}

	if len(during) != 1 || during[0].ID != "server-a" || during[0].BinaryVersion != "v0.3.0" ||
		!during[0].StartedAt.After(crashed.StartedAt) {
		t.Fatalf("rows while serving = %+v, want one row server-a at v0.3.0 of this start", during)
	}

	rows, err := st.ListInstances(t.Context())
	if err != nil || len(rows) != 0 {
		t.Fatalf("rows after the stop = %+v, %v, want none", rows, err)
	}
}

// TestInstanceNameHostile sends each hostile name straight to NewServer, as
// if the flag check of the serve command failed. NewServer must refuse each
// one with ErrInvalidOption before it writes a row.
func TestInstanceNameHostile(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"Server-A", "server a", "server_a", "server/a", "server\na", "server\ra", "-server", "server-",
		"ins-abcdefghijklmnopqrst", strings.Repeat("a", 65), "../server",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			st, blobs, authn := requireServerPorts(t)

			opts := slices.Concat(fullServerOptions(t, st, blobs, authn), []dustpan.Option{
				dustpan.WithInstanceName(name),
				dustpan.WithInstanceStore(st),
			})

			if _, err := dustpan.NewServer(opts...); !errors.Is(err, dustpan.ErrInvalidOption) {
				t.Fatalf("NewServer with instance name %q = %v, want ErrInvalidOption", name, err)
			}
		})
	}
}
