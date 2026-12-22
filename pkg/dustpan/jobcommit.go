package dustpan

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/gitfetch"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// jobCommits is the job.CommitResolver over the connections to a Git host.
type jobCommits struct {
	connections gitfetch.Connections
}

var _ job.CommitResolver = jobCommits{connections: nil}

// errGitHostAnswer is the error of an answer that the resolver does not know. It
// names no text of the Git host.
var errGitHostAnswer = errors.New("the Git host gave an answer that the server cannot use")

// Resolve implements job.CommitResolver. It looks for a branch with the exact
// name of the ref first, because the general lookup of a Git host also finds a
// tag and a commit ID and does not tell which one it found.
func (c jobCommits) Resolve(
	ctx context.Context, e audit.Entry, ns namespace.Name, loc job.Location,
) (job.Commit, error) {
	none := job.Commit{ID: "", Branch: false}

	conn, err := c.connections.Open(ctx, e, ns, loc.Connection)

	switch {
	case errors.Is(err, forge.ErrConnectionNotFound), errors.Is(err, forge.ErrAuth):
		return none, identity.ErrDenied
	case errors.Is(err, forge.ErrUnavailable):
		return none, commitError(err)
	case err != nil:
		return none, fmt.Errorf("open the connection of the code location: %w", err)
	}

	repo, ok := gitfetch.RepositoryName(conn, loc.Repository)
	if !ok {
		return none, job.ErrRefNotFound
	}

	id, err := conn.BranchHead(ctx, repo, loc.Ref)
	if err == nil {
		return job.Commit{ID: id, Branch: true}, nil
	}

	if !errors.Is(err, forge.ErrNotFound) {
		return none, commitError(err)
	}

	head, err := conn.Head(ctx, repo, loc.Ref)
	if err != nil {
		return none, commitError(err)
	}

	return job.Commit{ID: head.ID, Branch: false}, nil
}

// commitError maps an error of the Git host port to an error of the resolver. It
// drops the text of err, which can hold a text of the Git host.
func commitError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, forge.ErrNotFound), errors.Is(err, forge.ErrInvalid):
		return job.ErrRefNotFound
	case errors.Is(err, forge.ErrAuth), errors.Is(err, forge.ErrRefused):
		return identity.ErrDenied
	case errors.Is(err, forge.ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		after, _ := forge.RetryAfter(err)

		return &job.SourceUnavailableError{After: after}
	default:
		return errGitHostAnswer
	}
}

// setJobSource gives the service the connections to the Git host, so that a
// start fixes the commit of its ref. A server with no connections has no
// location that names one: the planner refuses it.
//
// Filters stays nil until the server runs the fetch of a source snapshot: an
// operation that no runner knows would wait without an end. The audit entry of
// each start says that the job has no source snapshot.
func setJobSource(c *job.ServiceConfig, svc services, cfg *settings) error {
	if svc.forgeSvc == nil {
		return nil
	}

	starts, ok := cfg.jobStore.(job.SourceStore)
	if !ok {
		return errNoSourceStore
	}

	c.Source = &job.SourceConfig{Commits: jobCommits{connections: svc.forgeSvc}, Store: starts, Filters: nil}

	return nil
}

// errNoSourceStore stops a server that would lose the commit of a retry.
var errNoSourceStore = errors.New("a server with connections to a Git host needs a job store that implements " +
	"job.SourceStore")
