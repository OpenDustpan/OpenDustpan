package run

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// credentialCounter counts the requests for credentials and gives each call to
// the guard transport.
type credentialCounter struct {
	inner *guardTransport
	mu    sync.Mutex
	calls int
}

// Do counts a request for credentials and answers each call with the guard
// transport.
func (c *credentialCounter) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	if req.Path == protocol.PathSessionCredentials {
		c.mu.Lock()
		c.calls++
		c.mu.Unlock()
	}

	resp, err := c.inner.Do(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("guard transport: %w", err)
	}

	return resp, nil
}

// count returns the number of requests for credentials.
func (c *credentialCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.calls
}

// TestOpenToolHelperRefusesBeforeTheRequest sends a hostile step directory or
// server URL directly to openToolHelper. Each row fails with ErrStepRefused
// before the launcher asks for the credentials, so no token reaches the
// launcher and the command gets no variable.
//
// Removal test: remove the check of the step directory or of the host in
// openToolHelper, and the launcher asks for the credentials.
func TestOpenToolHelperRefusesBeforeTheRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		server string
		// dir is the step directory; temp replaces it with a new directory.
		dir  string
		temp bool
	}{
		{"no step directory", "https://dustpan.example.com", "", false},
		{"a relative step directory", "https://dustpan.example.com", "s-0", false},
		{"a server URL with no host", "https:///path", "", true},
		{"a server URL with no scheme", "dustpan.example.com", "", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tr := newGuardTransport()
			a := assignmentOf("", "")
			a.ServerURL = tc.server
			r := guardRun(t, tr, a)

			counter := &credentialCounter{inner: tr, mu: sync.Mutex{}, calls: 0}
			r.cfg.Client.Transport = counter
			r.stepDirPath = tc.dir
			if tc.temp {
				r.stepDirPath = t.TempDir()
			}

			step := stepOf()
			step.Role = string(job.RoleTool)
			cmd := exec.CommandContext(t.Context(), "true")
			log := launcher.NewMasker(func([]byte) error { return nil })

			h, err := r.openToolHelper(t.Context(), &step, cmd, log)
			if !errors.Is(err, ErrStepRefused) || h != nil {
				t.Fatalf("openToolHelper = %v, %v; want ErrStepRefused and no helper", h, err)
			}

			if n := counter.count(); n != 0 {
				t.Fatalf("credential requests = %d, want 0", n)
			}

			if cmd.Env != nil {
				t.Fatalf("command environment = %q, want none", cmd.Env)
			}
		})
	}
}
