package selfservice

import (
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// ApplyOrigin is where the state write of an applied revision came from, as far
// as the server can prove it.
type ApplyOrigin string

// The origins of an apply. The server cannot tell the CI of a team from a
// workstation, so no value claims one of the two.
const (
	// ApplyOriginJob is a job: its job token wrote the state, or the job
	// succeeded and wrote no state.
	ApplyOriginJob ApplyOrigin = "job"
	// ApplyOriginWorkload is a workload that proved its identity to a trust
	// rule, for example a CI pipeline. The rule does not say that it is one.
	ApplyOriginWorkload ApplyOrigin = "workload"
	// ApplyOriginUnknown is each other writer. An access token works the same
	// from a CI and from a workstation.
	ApplyOriginUnknown ApplyOrigin = "unknown"
	// ApplyOriginNotRecorded is an apply whose facts the server could not
	// record. Applied.Cause says why.
	ApplyOriginNotRecorded ApplyOrigin = "not-recorded"
)

// ApplyKindBootstrap is the kind of the bootstrap administrator in the record of
// an apply. It is no identity.Kind, because the administrator has no record of a
// principal.
const ApplyKindBootstrap = "bootstrap-administrator"

// The limits of the texts of AppliedFacts, in bytes. The record of a revision
// keeps room for them.
const (
	MaxAppliedSubjectBytes = 1 << 10
	MaxAppliedIDBytes      = 256
)

// AppliedFacts are what the server knows of the state write that applied a
// revision. No field comes from a text that the client reports, for example a
// commit or an environment.
type AppliedFacts struct {
	// Version is the ID of the state version.
	Version string
	// Subject, PrincipalKind, Credential and TokenID name who wrote the state
	// version, and with what. PrincipalKind is empty only for Bootstrap. TokenID
	// is empty for a credential with no stored access token.
	Subject       string
	PrincipalKind identity.Kind
	Credential    identity.Credential
	TokenID       string
	// Bootstrap is true for the bootstrap administrator. It is the answer of
	// principal.IsBootstrapIdentity for the principal that the server
	// authenticated, and never comes from a subject.
	Bootstrap bool
	// Job is the job of the job token of the write, or the job that succeeded
	// with NoWrite.
	Job job.ID
	// NoWrite is true for a job that succeeded and wrote no state version,
	// because its plan had no change. Then only Job is set.
	NoWrite bool
}

// ApplyCause is why the store could not record how a revision was applied. It is
// one of a fixed list, so no text of a caller and no raw error is in a record.
type ApplyCause string

// The causes of an apply that is not recorded.
const (
	// ApplyCauseMissing: no fact of the state write is known.
	ApplyCauseMissing ApplyCause = "facts-missing"
	// ApplyCauseVersion: the state version is missing.
	ApplyCauseVersion ApplyCause = "state-version-missing"
	// ApplyCausePrincipal: the subject of the principal is missing.
	ApplyCausePrincipal ApplyCause = "principal-missing"
	// ApplyCauseKind: the kind of the principal is missing or not known, and it
	// is not the bootstrap administrator.
	ApplyCauseKind ApplyCause = "principal-kind-unknown"
	// ApplyCauseAuth: the kind of the credential is missing or not known.
	ApplyCauseAuth ApplyCause = "credential-unknown"
	// ApplyCauseID: an ID is too long or is not plain text.
	ApplyCauseID ApplyCause = "id-not-valid"
	// ApplyCauseConflict: the facts do not agree, for example a job with no job
	// token.
	ApplyCauseConflict ApplyCause = "facts-conflict"
)

func (c ApplyCause) known() bool {
	return slices.Contains([]ApplyCause{
		ApplyCauseMissing, ApplyCauseVersion, ApplyCausePrincipal, ApplyCauseKind, ApplyCauseAuth,
		ApplyCauseID, ApplyCauseConflict,
	}, c)
}

// Applied is how a revision was applied: its facts, or the cause why they could
// not be recorded. Only the functions of this file make one. It does not
// change.
type Applied struct {
	cause ApplyCause
	facts AppliedFacts
}

// NewApplied returns the record of f, or ErrInvalid for facts that are not
// complete or that do not agree. It keeps the subject as ClipReason keeps a
// reason, at most MaxAppliedSubjectBytes, because an identity provider can give
// any subject.
func NewApplied(f AppliedFacts) (*Applied, error) {
	f.Subject = clip(f.Subject, MaxAppliedSubjectBytes)

	if cause := f.check(); cause != "" {
		return nil, fmt.Errorf("%w: the facts of an apply: %s", ErrInvalid, cause)
	}

	return &Applied{cause: "", facts: f}, nil
}

// NewUnrecorded returns the record of an apply whose facts could not be
// recorded because of cause, or ErrInvalid for a cause that is not in the list.
func NewUnrecorded(cause ApplyCause) (*Applied, error) {
	if !cause.known() {
		return nil, fmt.Errorf("%w: a cause that is not in the list", ErrInvalid)
	}

	var none AppliedFacts

	return &Applied{cause: cause, facts: none}, nil
}

// RecordApplied returns the record of f for a request whose home is home. It
// always returns one: facts that NewApplied or CheckAppliedHome refuses give a
// record with the cause and with none of f. So no fact keeps a revision in
// flight or fails a state write. The caller must match the job first.
func RecordApplied(home HomeKind, f AppliedFacts) *Applied {
	f.Subject = clip(f.Subject, MaxAppliedSubjectBytes)

	cause := f.check()
	if cause == "" && f.NoWrite && home == HomeGit {
		cause = ApplyCauseConflict
	}

	if cause != "" {
		var none AppliedFacts

		return &Applied{cause: cause, facts: none}
	}

	return &Applied{cause: "", facts: f}
}

// check returns why f is no record of an apply, or an empty cause.
func (f *AppliedFacts) check() ApplyCause {
	var none AppliedFacts

	switch {
	case *f == none:
		return ApplyCauseMissing
	case !f.validIDs():
		return ApplyCauseID
	case f.NoWrite:
		if *f != noWrite(f.Job) || f.Job == "" {
			return ApplyCauseConflict
		}

		return ""
	case f.Version == "":
		return ApplyCauseVersion
	default:
		return f.checkWriter()
	}
}

func (f *AppliedFacts) checkWriter() ApplyCause {
	switch {
	case f.Subject == "":
		return ApplyCausePrincipal
	case !f.Bootstrap && !f.PrincipalKind.Known():
		return ApplyCauseKind
	case !knownCredential(f.Credential):
		return ApplyCauseAuth
	case f.Bootstrap && !f.agreesWithBootstrap():
		return ApplyCauseConflict
	case (f.Credential == identity.CredentialJobToken) != (f.Job != ""):
		return ApplyCauseConflict
	default:
		return ""
	}
}

// agreesWithBootstrap reports whether the other facts can be the ones of the
// bootstrap administrator: it has no record, so no kind and no stored token,
// and no session and no trust rule give it.
func (f *AppliedFacts) agreesWithBootstrap() bool {
	return f.PrincipalKind == "" && f.TokenID == "" &&
		(f.Credential == identity.CredentialAccessToken || f.Credential == identity.CredentialJobToken)
}

func noWrite(id job.ID) AppliedFacts {
	return AppliedFacts{
		Version:       "",
		Subject:       "",
		PrincipalKind: "",
		Credential:    "",
		TokenID:       "",
		Bootstrap:     false,
		Job:           id,
		NoWrite:       true,
	}
}

// knownCredential reports whether a request can have the credential c.
// identity.CredentialServer is not one: no request has it.
func knownCredential(c identity.Credential) bool {
	return slices.Contains([]identity.Credential{
		identity.CredentialSession, identity.CredentialAccessToken, identity.CredentialJobToken,
		identity.CredentialTrustToken,
	}, c)
}

// validIDs reports whether each ID, which the server made, is short and plain.
func (f *AppliedFacts) validIDs() bool {
	for _, c := range []struct {
		text  string
		limit int
	}{
		{f.Version, MaxAppliedIDBytes},
		{f.TokenID, MaxAppliedIDBytes},
		{string(f.Job), audit.MaxJobIDLen},
	} {
		if len(c.text) > c.limit || !utf8.ValidString(c.text) || ident.HasHidden(c.text) {
			return false
		}
	}

	return true
}

// Facts returns the facts of a. They are empty when a has a cause.
func (a *Applied) Facts() AppliedFacts { return a.facts }

// Cause returns why the facts of a are not recorded, or an empty cause.
func (a *Applied) Cause() ApplyCause { return a.cause }

// PrincipalKind returns the kind of the writer: ApplyKindBootstrap, or the kind
// of its principal record.
func (a *Applied) PrincipalKind() string {
	if a.facts.Bootstrap {
		return ApplyKindBootstrap
	}

	return string(a.facts.PrincipalKind)
}

// Origin returns the origin of the apply. It comes only from the credential
// that the server checked.
func (a *Applied) Origin() ApplyOrigin {
	switch {
	case a.cause != "":
		return ApplyOriginNotRecorded
	case a.facts.NoWrite, a.facts.Credential == identity.CredentialJobToken:
		return ApplyOriginJob
	case a.facts.Credential == identity.CredentialTrustToken:
		return ApplyOriginWorkload
	default:
		return ApplyOriginUnknown
	}
}

// Changes returns the facts of a for the audit entry of the apply. An empty
// fact has no change. The state version of an apply with no write is "none". A
// subject with a hidden character is a quoted ASCII text with escapes, because
// the audit log refuses the character.
func (a *Applied) Changes() []audit.Change {
	f := &a.facts

	version := f.Version
	if f.NoWrite {
		version = "none"
	}

	subject := f.Subject
	if ident.HasHidden(subject) {
		subject = strconv.QuoteToASCII(subject)
	}

	var out []audit.Change

	for _, c := range [][2]string{
		{"apply-origin", string(a.Origin())},
		{"apply-cause", string(a.cause)},
		{"apply-state-version", version},
		{"apply-subject", subject},
		{"apply-principal-kind", a.PrincipalKind()},
		{"apply-credential", string(f.Credential)},
		{"apply-token", f.TokenID},
		{"apply-job", string(f.Job)},
	} {
		if c[1] != "" {
			out = append(out, audit.Change{Key: c[0], Old: nil, New: c[1], Layer: "", TakesEffect: ""})
		}
	}

	return out
}

// CheckApplied checks that a revision in state, whose job is id, has the facts
// of its apply exactly when it is applied. An apply with no state write must be
// the one of its own job.
func CheckApplied(state RevisionState, id job.ID, a *Applied) error {
	switch {
	case state == StateApplied && a == nil:
		return fmt.Errorf("%w: an applied revision says how it was applied", ErrInvalid)
	case state != StateApplied && a != nil:
		return fmt.Errorf("%w: a revision that is %s was not applied", ErrInvalid, state)
	case a != nil && a.facts.NoWrite && a.facts.Job != id:
		return fmt.Errorf("%w: the job %q with no state write is not the job %q of the revision",
			ErrInvalid, a.facts.Job, id)
	default:
		return nil
	}
}

// CheckAppliedHome refuses an apply with no state write for a request in git:
// only a state write closes a write-back job.
func CheckAppliedHome(kind HomeKind, a *Applied) error {
	if a != nil && a.facts.NoWrite && kind == HomeGit {
		return fmt.Errorf("%w: a request in git is applied by a state write", ErrInvalid)
	}

	return nil
}

// CheckAppliedEntry checks that one entry of e holds each of a.Changes, so the
// audit log says how the revision was applied. A nil a needs no entry.
func CheckAppliedEntry(e []audit.Entry, a *Applied) error {
	if a == nil {
		return nil
	}

	want := a.Changes()

	for i := range e {
		missing := slices.ContainsFunc(want, func(w audit.Change) bool {
			return !slices.ContainsFunc(
				e[i].Changes,
				func(c audit.Change) bool { return c.Key == w.Key && c.New == w.New },
			)
		})
		if !missing {
			return nil
		}
	}

	return fmt.Errorf("%w: no entry says how the revision was applied", audit.ErrInvalidEntry)
}
