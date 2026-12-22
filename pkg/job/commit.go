package job

import (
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
	// RevisionServer is a commit that the planner of the server chose for the
	// job. No request names it.
	RevisionServer RevisionSource = "server"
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
	case RevisionNone, RevisionRequest, RevisionServer, RevisionBranch, RevisionRef:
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

// SourceWrite is what StartStore.CreateWithSource stores. The fields other than
// Filter are the arguments of Store.Create.
type SourceWrite struct {
	Job      *Job
	Dispatch *durable.StartRequest
	// Filter is the source filter of the fetch.
	Filter  source.Filter
	Fence   namespace.Fence
	Entries []audit.Entry
}

// RefNotFoundError is the refusal of a start whose ref, or whose commit, does not
// exist. It wraps ErrRefNotFound.
type RefNotFoundError struct {
	Repository string
	// Ref is the ref, or the commit that the request names.
	Ref string
}

// Error implements error. It is the text for the caller too.
func (e *RefNotFoundError) Error() string {
	return fmt.Sprintf(
		"the connection finds no ref or commit %s in the repository %s: check the two names and the access "+
			"of the connection",
		ident.Echo(e.Ref),
		ident.Echo(e.Repository),
	)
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
