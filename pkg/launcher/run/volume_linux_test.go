package run_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// slowExchange lets the request time out after the launcher makes the step root.
type slowExchange struct {
	dir         string
	calls       int
	sawRoot     bool
	sawDeadline bool
}

func (s *slowExchange) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	s.calls++

	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("read the volume: %w", err)
	}

	s.sawRoot = req.Method == http.MethodPost && req.Path == protocol.PathSession &&
		len(entries) == 1 && entries[0].IsDir() && strings.HasPrefix(entries[0].Name(), "steps-")

	call, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	<-call.Done()
	s.sawDeadline = errors.Is(call.Err(), context.DeadlineExceeded)

	return nil, fmt.Errorf("session exchange: %w", call.Err())
}

// TestSessionTimeoutRemovesStepRoot checks cleanup before a claim exists.
// Skipping closeStepRoot on a failed exchange leaves a directory in the volume.
func TestSessionTimeoutRemovesStepRoot(t *testing.T) {
	t.Parallel()

	dir, err := (launcher.TmpfsVolume{}).Prepare("/dev/shm")
	if err != nil {
		t.Skipf("needs a writable memory volume: %v", err)
	}

	t.Cleanup(func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			t.Error(removeErr)
		}
	})

	synctest.Test(t, func(t *testing.T) {
		cfg := config(t, newFake())
		exchange := &slowExchange{dir: dir, calls: 0, sawRoot: false, sawDeadline: false}
		cfg.SecretsDir = dir
		cfg.Client.Transport = exchange

		wantExit(t, cfg, launcher.ExitHandoff)

		if !exchange.sawDeadline {
			t.Fatal("want the session request to end with context.DeadlineExceeded")
		}

		if exchange.calls != 1 || !exchange.sawRoot {
			t.Fatal("want only one session request with the step root present")
		}

		if len(cfg.audit.calls) != 0 || len(cfg.audit.kills) != 0 || len(cfg.audit.failures) != 0 {
			t.Error("unexpected audit record before the session opened")
		}

		if strings.Count(cfg.messages.String(), `level=WARN msg="open the job session"`) != 1 {
			t.Error("want one warning for the failed exchange")
		}
	})

	left, err := os.ReadDir(dir)
	if err != nil || len(left) != 0 {
		t.Fatalf("entries after timeout = %d, error %v, want an empty directory", len(left), err)
	}
}
