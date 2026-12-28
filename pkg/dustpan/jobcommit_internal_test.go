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
	"opendustpan.org/opendustpan/pkg/source"
)

const (
	branchCommit = "0123456789abcdef0123456789abcdef01234567"
	tagCommit    = "89abcdef0123456789abcdef0123456789abcdef"
	// hostDetail stands for a text of the Git host that holds a token.
	hostDetail = "ghs_detail"
)

// errHostDetail is an error that the adapter does not know.
var errHostDetail = errors.New(hostDetail)

// hostCommit is an answer of the adapter.
type hostCommit struct {
	ID     string
	Branch bool
}

// commitHost is a connection whose repository acme/infra has the branch main and
// the tag v1.
type commitHost struct {
	forge.Forge

	openErr   error
	branchErr error
	tagErr    error
	headErr   error
	calls     []string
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

func (h *commitHost) TagCommit(_ context.Context, repo, tag string) (string, error) {
	h.calls = append(h.calls, "tag "+repo+" "+tag)

	switch {
	case h.tagErr != nil:
		return "", h.tagErr
	case repo == "acme/infra" && tag == "v1":
		return tagCommit, nil
	default:
		return "", forge.ErrNotFound
	}
}

// Head finds more than a branch and a tag, as the general lookup of a Git host does.
func (h *commitHost) Head(_ context.Context, repo, ref string) (forge.Commit, error) {
	h.calls = append(h.calls, "head "+repo+" "+ref)

	switch {
	case h.headErr != nil:
		return forge.Commit{}, h.headErr
	case repo == "acme/infra" && (ref == "v1" || ref == tagCommit || ref == "pull/7/head" || ref == "x-g"+tagCommit):
		return forge.Commit{ID: tagCommit, Time: time.Unix(1, 0)}, nil
	default:
		return forge.Commit{}, forge.ErrNotFound
	}
}

// commits returns the adapter over the connection gh-1 of the namespace acme.
func (h *commitHost) commits() jobCommits {
	return jobCommits{open: func(_ context.Context, _ audit.Entry, ns namespace.Name, id string) (forge.Forge, error) {
		if h.openErr != nil {
			return nil, h.openErr
		}

		if ns != "acme" || id != "gh-1" {
			return nil, forge.ErrConnectionNotFound
		}

		return h, nil
	}}
}

func resolveCommit(t *testing.T, h *commitHost, connection, repository, ref string) (hostCommit, error) {
	t.Helper()

	var e audit.Entry

	id, branch, err := h.commits().resolve(t.Context(), e, "acme", job.Location{
		Connection: connection, Repository: repository, Ref: ref, Directory: "", Revision: "",
	})

	return hostCommit{ID: id, Branch: branch}, err
}

func newCommitHost() *commitHost {
	return &commitHost{Forge: nil, openErr: nil, branchErr: nil, tagErr: nil, headErr: nil, calls: nil}
}

// TestJobCommitsResolve proves which refs the adapter finds, and that only the
// exact name of a branch counts as a branch.
func TestJobCommitsResolve(t *testing.T) {
	t.Parallel()

	branch, tag := hostCommit{ID: branchCommit, Branch: true}, hostCommit{ID: tagCommit, Branch: false}
	none := hostCommit{ID: "", Branch: false}

	for _, tt := range []struct {
		name, connection, repository, ref string
		want                              hostCommit
		err                               error
	}{
		{"a branch", "gh-1", "acme/infra", "main", branch, nil},
		{"a branch of a git address", "gh-1", "https://git.example.com/acme/infra.git", "main", branch, nil},
		{"a tag", "gh-1", "acme/infra", "v1", tag, nil},
		{"a ref that does not exist", "gh-1", "acme/infra", "gone", none, job.ErrRefNotFound},
		{"the head of a pull request", "gh-1", "acme/infra", "pull/7/head", none, job.ErrRefNotFound},
		{"a revision expression", "gh-1", "acme/infra", "x-g" + tagCommit, none, job.ErrRefNotFound},
		{"a commit ID as a ref", "gh-1", "acme/infra", tagCommit, none, job.ErrRefNotFound},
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
		{wrap(fmt.Errorf("%w: %w", forge.ErrAuth, forge.ErrUnavailable)), job.ErrSourceUnavailable},
		{wrap(fmt.Errorf("%w: %w", forge.ErrNotFound, forge.ErrUnavailable)), job.ErrSourceUnavailable},
		{wrap(forge.ErrRefused), identity.ErrDenied},
		{wrap(forge.ErrInvalid), job.ErrRefNotFound},
		{wrap(fmt.Errorf("%w: %w", forge.ErrInvalid, forge.ErrAddressRefused)), identity.ErrDenied},
		{wrap(fmt.Errorf("%w: %w", forge.ErrUnavailable, forge.ErrAddressRefused)), identity.ErrDenied},
		{wrap(forge.ErrTooLarge), errGitHostAnswer},
		{errHostDetail, errGitHostAnswer},
	} {
		inBranch, inTag := newCommitHost(), newCommitHost()
		inBranch.branchErr, inTag.tagErr = tt.err, tt.err

		for _, h := range []*commitHost{inBranch, inTag} {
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
}

// TestJobCommitsOpenErrors proves the errors of a connection that does not open.
func TestJobCommitsOpenErrors(t *testing.T) {
	t.Parallel()

	// Open wraps both errors when it could not read a record: a later start can
	// pass, so it is no denial.
	h := newCommitHost()
	h.openErr = fmt.Errorf("%w: %w: %w", forge.ErrAuth, forge.ErrNoRegistration, forge.ErrUnavailable)

	if _, err := resolveCommit(t, h, "gh-1", "acme/infra", "main"); !errors.Is(err, job.ErrSourceUnavailable) ||
		errors.Is(err, identity.ErrDenied) {
		t.Errorf("Open = %v: resolve = %v, want ErrSourceUnavailable", h.openErr, err)
	}

	for _, refused := range []error{
		forge.ErrConnectionNotFound, fmt.Errorf("%w: %w", forge.ErrAuth, forge.ErrInstallationNotAssigned),
	} {
		denied := newCommitHost()
		denied.openErr = refused

		if _, err := resolveCommit(t, denied, "gh-1", "acme/infra", "main"); !errors.Is(err, identity.ErrDenied) ||
			len(denied.calls) != 0 {
			t.Errorf("Open = %v: Resolve = %v, want ErrDenied and no call", refused, err)
		}
	}

	// A registration that is not valid is a fault of the server. The error does not
	// wrap an error of the Git host port, so each route gives the same answer.
	h = newCommitHost()
	h.openErr = fmt.Errorf("read the registration: %w", forge.ErrInvalid)

	if _, err := resolveCommit(t, h, "gh-1", "acme/infra", "main"); !errors.Is(err, errOpenConnection) ||
		errors.Is(err, forge.ErrInvalid) || errors.Is(err, job.ErrRefNotFound) {
		t.Errorf("Open = %v: resolve = %v, want errOpenConnection alone", h.openErr, err)
	}

	// A store that does not answer keeps its error, so that each route says when to
	// try again.
	h = newCommitHost()
	h.openErr = fmt.Errorf("read the connection: %w", namespace.ErrUnavailable)

	if _, err := resolveCommit(t, h, "gh-1", "acme/infra", "main"); !errors.Is(err, namespace.ErrUnavailable) ||
		errors.Is(err, identity.ErrDenied) || len(h.calls) != 0 {
		t.Errorf("Open = %v: resolve = %v, want ErrUnavailable and no call", h.openErr, err)
	}
}

// TestJobCommitsLookForATagOnlyWithNoBranch proves that only the answer "no such
// branch" goes on to the tags. After another error, a tag with the name of the branch
// could take its place.
func TestJobCommitsLookForATagOnlyWithNoBranch(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		err, want error
		calls     []string
	}{
		{forge.ErrNotFound, nil, []string{"branch acme/infra v1", "tag acme/infra v1"}},
		{forge.ErrInvalid, job.ErrRefNotFound, []string{"branch acme/infra v1"}},
		{
			fmt.Errorf("%w: %w", forge.ErrNotFound, forge.ErrUnavailable), job.ErrSourceUnavailable,
			[]string{"branch acme/infra v1"},
		},
		{
			fmt.Errorf("%w: %w", forge.ErrNotFound, forge.ErrAddressRefused), identity.ErrDenied,
			[]string{"branch acme/infra v1"},
		},
	} {
		h := newCommitHost()
		h.branchErr = tt.err

		_, err := resolveCommit(t, h, "gh-1", "acme/infra", "v1")
		if !errors.Is(err, tt.want) || !slices.Equal(h.calls, tt.calls) {
			t.Errorf(
				"resolve after %v = %v with the calls %v, want %v with %v",
				tt.err,
				err,
				h.calls,
				tt.want,
				tt.calls,
			)
		}
	}
}

// TestJobCommitsNamedCommit proves that a commit ID goes to the Git host, that it
// never counts as a branch, and that its failures map as those of a ref.
func TestJobCommitsNamedCommit(t *testing.T) {
	t.Parallel()

	var e audit.Entry

	loc := job.Location{
		Connection: "gh-1", Repository: "acme/infra", Ref: "main", Directory: "", Revision: tagCommit,
	}
	h := newCommitHost()

	id, branch, err := h.commits().resolve(t.Context(), e, "acme", loc)
	if err != nil || id != tagCommit || branch ||
		!slices.Equal(h.calls, []string{"head acme/infra " + tagCommit}) {
		t.Errorf("resolve = %q, %v, %v with the calls %v; want the commit", id, branch, err, h.calls)
	}

	loc.Revision = branchCommit

	_, _, err = h.commits().resolve(t.Context(), e, "acme", loc)
	if !errors.Is(
		err,
		job.ErrRefNotFound,
	) {
		t.Errorf("an unknown commit = %v, want ErrRefNotFound", err)
	}

	h.headErr = errHostDetail
	_, _, err = h.commits().resolve(t.Context(), e, "acme", loc)
	if !errors.Is(
		err,
		errGitHostAnswer,
	) {
		t.Errorf("an unknown error = %v, want errGitHostAnswer", err)
	}
}

// noFilters is a set store of source filters.
type noFilters struct{ source.Filters }

// TestSetJobSource proves that only a server with connections asks a Git host for
// the commit of a job.
func TestSetJobSource(t *testing.T) {
	t.Parallel()

	var (
		c   job.ServiceConfig
		svc services
	)

	cfg := defaultSettings()

	setJobSource(&c, svc, cfg)

	if c.ResolveCommit != nil {
		t.Error("a server with no connections asks a Git host for a commit")
	}

	svc.forgeSvc = new(forge.Service)
	setJobSource(&c, svc, cfg)

	if c.ResolveCommit == nil {
		t.Error("a server with connections asks no Git host for a commit")
	}

	cfg.sourceFilters = noFilters{Filters: nil}
	setJobSource(&c, svc, cfg)

	if c.SourceFilter != nil {
		t.Error("a server that runs no fetch starts one")
	}
}
