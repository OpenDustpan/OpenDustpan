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

// errOpenConnection is the error of a connection that the server cannot open, for
// example one whose stored registration is not valid.
var errOpenConnection = errors.New("open the connection of the code location")

// resolve is job.ServiceConfig.ResolveCommit. It looks for a branch with the exact
// name of the ref, and then for a tag with that name. It never uses the general
// lookup of a Git host for a ref: that one also finds the head of a pull request, a
// part of a commit ID and a revision expression, and does not tell what it found.
func (c jobCommits) resolve(
	ctx context.Context, e audit.Entry, ns namespace.Name, loc job.Location,
) (string, bool, error) {
	conn, err := c.open(ctx, e, ns, loc.Connection)

	switch {
	case errors.Is(err, forge.ErrUnavailable):
		// Open also wraps ErrAuth when it could not read a record. That is a fault
		// of the server that a later start can pass, and not a refusal.
		return "", false, commitError(err)
	case errors.Is(err, forge.ErrConnectionNotFound), errors.Is(err, forge.ErrAuth):
		return "", false, identity.ErrDenied
	case errors.Is(err, namespace.ErrUnavailable):
		// The store does not answer. Each route tells the caller to try again, and
		// needs the chain for that.
		return "", false, fmt.Errorf("%w: %w", errOpenConnection, err)
	case err != nil:
		// The error keeps the text and not the chain: each route that starts a job
		// then gives the same answer, and none takes it for an answer of a Git host.
		return "", false, fmt.Errorf("%w: %s", errOpenConnection, err.Error())
	}

	repo, ok := gitfetch.RepositoryName(conn, loc.Repository)
	if !ok {
		return "", false, job.ErrRefNotFound
	}

	if loc.Revision != "" {
		head, headErr := conn.Head(ctx, repo, loc.Revision)
		if headErr != nil {
			return "", false, commitError(headErr)
		}

		return head.ID, false, nil
	}

	id, err := conn.BranchHead(ctx, repo, loc.Ref)
	if err == nil {
		return id, true, nil
	}

	// Only a clear "no such branch" goes on to the tags. After any other error a tag
	// could take the place of a branch that exists.
	mapped := commitError(err)
	if !errors.Is(err, forge.ErrNotFound) || !errors.Is(mapped, job.ErrRefNotFound) {
		return "", false, mapped
	}

	id, err = conn.TagCommit(ctx, repo, loc.Ref)
	if err != nil {
		return "", false, commitError(err)
	}

	return id, false, nil
}

// commitError maps an error of the Git host port to an error of the resolver. It
// drops the text of err, which can hold a text of the Git host.
func commitError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, forge.ErrAddressRefused):
		// Before the other cases: the address rules of the server refused the call. A
		// later start fails too, and the ref can exist.
		return identity.ErrDenied
	case errors.Is(err, forge.ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		// Before the cases below: an error that wraps two of them is a fault that a
		// later start can pass.
		after, _ := forge.RetryAfter(err)

		return &job.SourceUnavailableError{After: after}
	case errors.Is(err, forge.ErrNotFound), errors.Is(err, forge.ErrInvalid):
		return job.ErrRefNotFound
	case errors.Is(err, forge.ErrAuth), errors.Is(err, forge.ErrRefused):
		return identity.ErrDenied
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
// The start then refuses a job of a runner on a connection.
func setJobSource(c *job.ServiceConfig, svc services, cfg *settings) {
	if svc.forgeSvc == nil {
		return
	}

	c.ResolveCommit = jobCommits{open: svc.forgeSvc.Open}.resolve

	if cfg.sourceFilters != nil && fetchesSource(cfg, svc) {
		c.SourceFilter = cfg.sourceFilters.Filter
	}
}
