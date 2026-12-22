package dustpan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	branchCommit = "0123456789abcdef0123456789abcdef01234567"
	tagCommit    = "89abcdef0123456789abcdef0123456789abcdef"
	// hostDetail stands for a text of the Git host that holds a token.
	hostDetail = "ghs_detail"
)

// commitHost is a connection whose repository acme/infra has the branch main and
// the tag v1.
type commitHost struct {
	forge.Forge

	openErr   error
	branchErr error
	headErr   error
	calls     []string
}

func (h *commitHost) Open(_ context.Context, _ audit.Entry, ns namespace.Name, id string) (forge.Forge, error) {
	if h.openErr != nil {
		return nil, h.openErr
	}

	if ns != "acme" || id != "gh-1" {
		return nil, forge.ErrConnectionNotFound
	}

	return h, nil
}

func (*commitHost) GitURL(repo string) (string, error) {
	return "https://git.example.com/" + repo + ".git", nil
}

func (h *commitHost) BranchHead(_ context.Context, repo, branch string) (string, error) {
	h.calls = append(h.calls, "branch "+repo+" "+branch)

	switch {
	case h.branchErr != nil:
		return "", h.branchErr
	case repo == "acme/infra" && branch == "main":
		return branchCommit, nil
	default:
		return "", forge.ErrNotFound
	}
}

func (h *commitHost) Head(_ context.Context, repo, ref string) (forge.Commit, error) {
	h.calls = append(h.calls, "head "+repo+" "+ref)

	switch {
	case h.headErr != nil:
		return forge.Commit{}, h.headErr
	case repo == "acme/infra" && ref == "v1":
		return forge.Commit{ID: tagCommit, Time: time.Unix(1, 0)}, nil
	default:
		return forge.Commit{}, forge.ErrNotFound
	}
}

func resolveCommit(t *testing.T, h *commitHost, connection, repository, ref string) (job.Commit, error) {
	t.Helper()

	var e audit.Entry

	return jobCommits{connections: h}.Resolve(t.Context(), e, "acme", job.Location{
		Connection: connection, Repository: repository, Ref: ref, Directory: "", Revision: "",
	})
}

func newCommitHost() *commitHost {
	return &commitHost{Forge: nil, openErr: nil, branchErr: nil, headErr: nil, calls: nil}
}

// TestJobCommitsResolve proves which refs the adapter finds, and that only the
// exact name of a branch counts as a branch.
func TestJobCommitsResolve(t *testing.T) {
	t.Parallel()

	branch, tag := job.Commit{ID: branchCommit, Branch: true}, job.Commit{ID: tagCommit, Branch: false}
	none := job.Commit{ID: "", Branch: false}

	for _, tt := range []struct {
		name, connection, repository, ref string
		want                              job.Commit
		err                               error
	}{
		{"a branch", "gh-1", "acme/infra", "main", branch, nil},
		{"a branch of a git address", "gh-1", "https://git.example.com/acme/infra.git", "main", branch, nil},
		{"a tag", "gh-1", "acme/infra", "v1", tag, nil},
		{"a ref that does not exist", "gh-1", "acme/infra", "gone", none, job.ErrRefNotFound},
		{"a repository that does not exist", "gh-1", "acme/gone", "main", none, job.ErrRefNotFound},
		{"another host", "gh-1", "https://evil.example.com/acme/infra", "main", none, job.ErrRefNotFound},
		{"another connection", "gh-2", "acme/infra", "main", none, identity.ErrDenied},
	} {
		h := newCommitHost()

		got, err := resolveCommit(t, h, tt.connection, tt.repository, tt.ref)
		if got != tt.want || !errors.Is(err, tt.err) {
			t.Errorf("%s: Resolve = %+v, %v; want %+v, %v", tt.name, got, err, tt.want, tt.err)
		}
	}

	h := newCommitHost()
	if _, err := resolveCommit(t, h, "gh-1", "https://evil.example.com/acme/infra", "main"); err == nil ||
		len(h.calls) != 0 {
		t.Errorf("a URL of another host = %v with the calls %v, want an error and no call", err, h.calls)
	}

	h = newCommitHost()
	if _, err := resolveCommit(t, h, "gh-1", "acme/infra", "main"); err != nil ||
		!slices.Equal(h.calls, []string{"branch acme/infra main"}) {
		t.Errorf("a branch = %v with the calls %v, want one call", err, h.calls)
	}
}

// TestJobCommitsErrors proves the error of the adapter for each failure of the
// Git host, and that no error holds a text of the Git host.
func TestJobCommitsErrors(t *testing.T) {
	t.Parallel()

	wrap := func(err error) error { return fmt.Errorf("%w: %s", err, hostDetail) }

	for _, tt := range []struct {
		err, want error
	}{
		{forge.Unavailable(time.Minute, hostDetail), job.ErrSourceUnavailable},
		{wrap(context.DeadlineExceeded), job.ErrSourceUnavailable},
		{wrap(context.Canceled), context.Canceled},
		{wrap(forge.ErrAuth), identity.ErrDenied},
		{wrap(forge.ErrRefused), identity.ErrDenied},
		{wrap(forge.ErrInvalid), job.ErrRefNotFound},
		{wrap(forge.ErrTooLarge), errGitHostAnswer},
	} {
		inBranch, inHead := newCommitHost(), newCommitHost()
		inBranch.branchErr, inHead.headErr = tt.err, tt.err

		for _, h := range []*commitHost{inBranch, inHead} {
			_, err := resolveCommit(t, h, "gh-1", "acme/infra", "gone")
			if !errors.Is(err, tt.want) || strings.Contains(err.Error(), hostDetail) {
				t.Errorf("Resolve after %v = %v, want %v with no text of the Git host", tt.err, err, tt.want)
			}
		}
	}

	h := newCommitHost()
	h.branchErr = forge.Unavailable(time.Minute, hostDetail)

	_, err := resolveCommit(t, h, "gh-1", "acme/infra", "main")
	if u, ok := errors.AsType[*job.SourceUnavailableError](err); !ok || u.After != time.Minute {
		t.Errorf("Resolve = %v, want the wait of the Git host", err)
	}

	for _, refused := range []error{
		forge.ErrConnectionNotFound, fmt.Errorf("%w: %w", forge.ErrAuth, forge.ErrInstallationNotAssigned),
	} {
		h := newCommitHost()
		h.openErr = refused

		if _, err := resolveCommit(t, h, "gh-1", "acme/infra", "main"); !errors.Is(err, identity.ErrDenied) ||
			len(h.calls) != 0 {
			t.Errorf("Open = %v: Resolve = %v, want ErrDenied and no call", refused, err)
		}
	}
}

// plainJobStore is a job store that does not implement job.SourceStore.
type plainJobStore struct{ job.Store }

// TestSetJobSource proves that a server with connections resolves refs, and that
// it does not start over a store that would lose the commit of a retry.
func TestSetJobSource(t *testing.T) {
	t.Parallel()

	var (
		c   job.ServiceConfig
		svc services
	)

	cfg := new(settings)
	cfg.jobStore = plainJobStore{Store: nil}

	if err := setJobSource(&c, svc, cfg); err != nil || c.Source != nil {
		t.Errorf("a server with no connections = %+v, %v; want no source", c.Source, err)
	}

	svc.forgeSvc = new(forge.Service)
	if err := setJobSource(&c, svc, cfg); !errors.Is(err, errNoSourceStore) {
		t.Errorf("a store with no job.SourceStore = %v, want errNoSourceStore", err)
	}

	cfg.jobStore = struct {
		job.Store
		job.SourceStore
	}{Store: nil, SourceStore: nil}

	if err := setJobSource(&c, svc, cfg); err != nil || c.Source == nil || c.Source.Commits == nil {
		t.Errorf("a server with connections = %+v, %v; want the source ports", c.Source, err)
	}
}
