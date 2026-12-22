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

// jobCommits reads the commit of a job through the connections to a Git host.
type jobCommits struct {
	// open opens a connection of a namespace: forge.Service.Open.
	open func(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (forge.Forge, error)
}

// errGitHostAnswer is the error of an answer that the resolver does not know. It
// names no text of the Git host.
var errGitHostAnswer = errors.New("the Git host gave an answer that the server cannot use")

// resolve is job.ServiceConfig.ResolveCommit. It looks for a branch with the exact
// name of the ref first, because the general lookup of a Git host also finds a
// tag and a commit ID and does not tell which one it found.
func (c jobCommits) resolve(
	ctx context.Context, e audit.Entry, ns namespace.Name, loc job.Location,
) (string, bool, error) {
	conn, err := c.open(ctx, e, ns, loc.Connection)

	switch {
	case errors.Is(err, forge.ErrConnectionNotFound), errors.Is(err, forge.ErrAuth):
		return "", false, identity.ErrDenied
	case errors.Is(err, forge.ErrUnavailable):
		return "", false, commitError(err)
	case err != nil:
		return "", false, fmt.Errorf("open the connection of the code location: %w", err)
	}

	repo, ok := gitfetch.RepositoryName(conn, loc.Repository)
	if !ok {
		return "", false, job.ErrRefNotFound
	}

	if loc.Revision != "" {
		return headOf(ctx, conn, repo, loc.Revision)
	}

	id, err := conn.BranchHead(ctx, repo, loc.Ref)
	if err == nil {
		return id, true, nil
	}

	if !errors.Is(err, forge.ErrNotFound) {
		return "", false, commitError(err)
	}

	return headOf(ctx, conn, repo, loc.Ref)
}

// headOf returns the commit that the general lookup of the Git host finds for ref.
func headOf(ctx context.Context, conn forge.Forge, repo, ref string) (string, bool, error) {
	head, err := conn.Head(ctx, repo, ref)
	if err != nil {
		return "", false, commitError(err)
	}

	return head.ID, false, nil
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
// SourceFilter stays nil on a server whose worker does not run the fetch of a
// source snapshot: an operation that no runner knows would wait without an end.
// The audit entry of each start then says that the job has no source snapshot.
func setJobSource(c *job.ServiceConfig, svc services, cfg *settings) {
	if svc.forgeSvc == nil {
		return
	}

	c.ResolveCommit = jobCommits{open: svc.forgeSvc.Open}.resolve

	if cfg.sourceFilters != nil && fetchesSource(cfg, svc) {
		c.SourceFilter = cfg.sourceFilters.Filter
	}
}
