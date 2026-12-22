package job

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/source"
)

var (
	// ErrRefNotFound reports a start whose ref the connection to the Git host
	// does not find. No job exists.
	ErrRefNotFound = errors.New("the ref of the code location does not exist")
	// ErrSourceUnavailable reports a start that could not get the commit of its
	// ref or record the fetch of its code. No job exists, and a later start can
	// pass.
	ErrSourceUnavailable = errors.New("the code of the job is not available now")
)

// RevisionSource tells how the server got the commit of a code location.
type RevisionSource string

// The sources of the commit of a job.
const (
	// RevisionNone is a location with no commit.
	RevisionNone RevisionSource = ""
	// RevisionRequest is a commit that the start named. The server did not
	// check that a branch holds it.
	RevisionRequest RevisionSource = "request"
	// RevisionBranch is a commit that the server read as the head of the branch
	// with exactly the name of the ref.
	RevisionBranch RevisionSource = "branch"
	// RevisionRef is a commit that the server read for a ref that is not the
	// name of a branch, for example a tag.
	RevisionRef RevisionSource = "ref"
)

// Valid reports whether r is one of the sources of this package.
func (r RevisionSource) Valid() bool {
	switch r {
	case RevisionNone, RevisionRequest, RevisionBranch, RevisionRef:
		return true
	default:
		return false
	}
}

// Resolved reports whether the server got the commit from the ref.
func (r RevisionSource) Resolved() bool { return r == RevisionBranch || r == RevisionRef }

// RevisionSource returns how the server got Location.Revision. The service sets
// it at the start, so neither a request nor a planner decides it.
func (s *Spec) RevisionSource() RevisionSource { return s.revisionSource }

// WithRevisionSource returns a copy of s with the source r of its commit. It
// returns ErrInvalid, and s unchanged, for an unknown source, for a commit with
// no source or a source with no commit, and for a resolved commit that is not a
// full commit ID. A store uses it to read a job.
func (s *Spec) WithRevisionSource(r RevisionSource) (Spec, error) {
	out := *s

	if !r.Valid() || (r != RevisionNone && s.Location.Revision == "") ||
		(r.Resolved() && !fullCommit(s.Location.Revision)) {
		return out, fmt.Errorf("%w: the source of the commit does not match the code location", ErrInvalid)
	}

	out.revisionSource = r

	return out, nil
}

// Commit is the answer of a CommitResolver.
type Commit struct {
	// ID is the full commit ID.
	ID string
	// Branch is true when the commit is the head of the branch with exactly
	// the name of the ref, and false for a tag or another ref.
	Branch bool
}

// CommitResolver reads the commit of a ref from the Git host of a connection.
type CommitResolver interface {
	// Resolve returns the commit of loc.Ref in loc.Repository through the
	// connection loc.Connection of ns. e is the entry of the caller, for the
	// audit of a connection that the server refuses. It returns
	// ErrRefNotFound for a repository or a ref that the connection does not
	// find, with no difference between the two, identity.ErrDenied for a
	// connection that the namespace cannot use, and an error that wraps
	// ErrSourceUnavailable, for example a *SourceUnavailableError, when the Git
	// host gives no answer. No error holds a token or a text of the Git host.
	Resolve(ctx context.Context, e audit.Entry, ns namespace.Name, loc Location) (Commit, error)
}

// SourceFilters gives the source filter of a namespace. source.Filters
// implements it.
type SourceFilters interface {
	// Filter returns the source filter of ns.
	Filter(ctx context.Context, ns namespace.Name) (source.Filter, error)
}

// SourceStore is the part of the job store that a start with a code location of
// a connection needs. The store of the jobs implements it.
type SourceStore interface {
	// JobOfKey returns the job of ns that the stored idempotency key names, and
	// false when no job has the key or when the key is expired on the clock of
	// the store. key is Job.IdempotencyKey, not the key of the client. It
	// changes nothing.
	JobOfKey(ctx context.Context, ns namespace.Name, key string) (Job, bool, error)
	// CreateWithSource is Store.Create for a job whose code the server fetches.
	// In the transaction of the job it links the job to the live source
	// snapshot of its connection, repository, commit and filter f, and starts
	// the fetch of a snapshot that it had to make. When the key of j names a
	// job already, it links nothing and starts no fetch. It returns ErrInvalid
	// when the location has no connection, no repository or no full commit ID,
	// and ErrSourceUnavailable when other writes kept it from a live snapshot.
	// On every error it stores nothing: no job, no snapshot, no link and no
	// operation. It does not change j.
	CreateWithSource(ctx context.Context, j *Job, dispatch *durable.StartRequest, f source.Filter,
		fence namespace.Fence, e []audit.Entry) (stored Job, created bool, err error)
}

// SourceConfig holds the ports of a start whose code location names a
// connection to a Git host.
type SourceConfig struct {
	// Commits resolves the ref. It is required.
	Commits CommitResolver
	// Store finds the job of a retry and stores a job with its fetch. It is
	// required.
	Store SourceStore
	// Filters gives the filter of the fetch of a runner job. Nil means that this
	// server fetches no code: the start still fixes the commit, and its audit
	// entry says that the job has no source snapshot.
	Filters SourceFilters
}

// missingPort reports whether c lacks a required port. A nil c has no ports and
// lacks none.
func (c *SourceConfig) missingPort() bool {
	return c != nil && (c.Commits == nil || c.Store == nil)
}

// RefNotFoundError is the refusal of a start whose ref does not exist. It wraps
// ErrRefNotFound.
type RefNotFoundError struct {
	Repository string
	Ref        string
}

// Error implements error. It is the text for the caller too.
func (e *RefNotFoundError) Error() string {
	return fmt.Sprintf("the connection finds no ref %s in the repository %s: check the two names and the access "+
		"of the connection", ident.Echo(e.Ref), ident.Echo(e.Repository))
}

// Unwrap returns ErrRefNotFound.
func (*RefNotFoundError) Unwrap() error { return ErrRefNotFound }

// SourceUnavailableError is the refusal of a start that a later start can pass.
// It wraps ErrSourceUnavailable.
type SourceUnavailableError struct {
	// After is the wait that the Git host asked for, or 0.
	After time.Duration
}

// Error implements error. It is the text for the caller too.
func (*SourceUnavailableError) Error() string {
	return "the Git host did not give the commit of the ref: start the job again later"
}

// Unwrap returns ErrSourceUnavailable.
func (*SourceUnavailableError) Unwrap() error { return ErrSourceUnavailable }

// fullCommit reports whether id is a full commit ID: 40 or 64 lowercase hex
// characters.
func fullCommit(id string) bool {
	return (len(id) == sha1Length || len(id) == sha256Length) && isHex(id)
}

const (
	sha1Length   = 40
	sha256Length = 64
	// minAbbreviated is the shortest part of a commit ID that git reads as a
	// commit.
	minAbbreviated = 4
)

// namesCommit reports whether ref is the commit id itself or its first
// characters.
func namesCommit(ref, id string) bool {
	return len(ref) >= minAbbreviated && strings.HasPrefix(id, strings.ToLower(ref))
}
