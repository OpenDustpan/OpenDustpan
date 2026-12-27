package selfservice

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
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
	// Subject, in the safe form that NewApplied gives it, PrincipalKind,
	// Credential and TokenID name who wrote the state version, and with what.
	// PrincipalKind is empty only for Bootstrap. TokenID is empty for a
	// credential with no stored access token.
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
// not be recorded, with the facts that hold without the others: the state
// version and the job. Only the functions of this file make one. It does not
// change.
type Applied struct {
	cause ApplyCause
	facts AppliedFacts
}

// NewApplied returns the record of f, or ErrInvalid for facts that are not
// complete or that do not agree. It keeps the subject in its safe form
// (safeSubject), because an identity provider can give any subject.
func NewApplied(f AppliedFacts) (*Applied, error) {
	f.Subject = safeSubject(f.Subject)

	if cause := f.check(); cause != "" {
		return nil, fmt.Errorf("%w: the facts of an apply: %s", ErrInvalid, cause)
	}

	return &Applied{cause: "", facts: f}, nil
}

// StoredApplied returns the record of f, the facts of an Applied that a store
// kept. The subject is in its safe form already. It returns ErrInvalid for each
// other subject and for facts that NewApplied refuses.
func StoredApplied(f AppliedFacts) (*Applied, error) {
	if !isSafeSubject(f.Subject) {
		return nil, fmt.Errorf("%w: the subject of an apply is not in its safe form", ErrInvalid)
	}

	if cause := f.check(); cause != "" {
		return nil, fmt.Errorf("%w: the facts of an apply: %s", ErrInvalid, cause)
	}

	return &Applied{cause: "", facts: f}, nil
}

// plain reports whether s is UTF-8 with no hidden character.
func plain(s string) bool { return utf8.ValidString(s) && !ident.HasHidden(s) }

// quotedSubjectBytes is how much of a long subject its safe form shows.
const quotedSubjectBytes = 128

// longSubjectSeparator is between the quoted start of a long subject and the
// hash of all of it.
const longSubjectSeparator = " sha256:"

// safeSubject returns the form of the subject s that the record and the audit
// entry both have. An ordinary subject stays as it is, so a search finds it. A
// subject with a hidden character, with bytes that are not UTF-8 or with a quote
// at its start becomes a quoted ASCII text with escapes. A long one becomes the
// quoted start and the SHA-256 of all of it. Only a changed subject starts with
// a quote, and two subjects never have the same form.
func safeSubject(s string) string {
	short := len(s) <= MaxAppliedSubjectBytes
	if short && plain(s) && !strings.HasPrefix(s, `"`) {
		return s
	}

	if quoted := strconv.QuoteToASCII(s); short && len(quoted) <= MaxAppliedSubjectBytes {
		return quoted
	}

	return fmt.Sprintf(
		"%s%s%x",
		strconv.QuoteToASCII(s[:min(len(s), quotedSubjectBytes)]),
		longSubjectSeparator,
		sha256.Sum256([]byte(s)),
	)
}

// isSafeSubject reports whether safeSubject can give s.
func isSafeSubject(s string) bool {
	if len(s) > MaxAppliedSubjectBytes || !plain(s) {
		return false
	}

	if !strings.HasPrefix(s, `"`) {
		return true
	}

	if subject, err := strconv.Unquote(s); err == nil {
		return safeSubject(subject) == s
	}

	// The long form. The hash is of the whole subject, which is not kept, so
	// only its form can be checked. The start can hold the separator too, and the
	// hash cannot, so the last separator is the one of the form.
	quoted, sum, found := strings.CutLast(s, longSubjectSeparator)
	if !found {
		return false
	}

	start, err := strconv.Unquote(quoted)
	raw, hexErr := hex.DecodeString(sum)

	return err == nil && len(start) == quotedSubjectBytes && strconv.QuoteToASCII(start) == quoted &&
		hexErr == nil && len(raw) == sha256.Size && hex.EncodeToString(raw) == sum
}

// NewUnrecorded returns the record of an apply whose facts could not be
// recorded because of cause. kept has the facts that hold without the others:
// at most Version and Job. It returns ErrInvalid for a cause that is not in the
// list, and for kept facts that RecordApplied does not keep with that cause.
func NewUnrecorded(cause ApplyCause, kept AppliedFacts) (*Applied, error) {
	if !cause.known() {
		return nil, fmt.Errorf("%w: a cause that is not in the list", ErrInvalid)
	}

	var only AppliedFacts

	only.Version, only.Job = kept.Version, kept.Job

	if kept != only || !kept.validIDs() || !cause.agrees(&kept) {
		return nil, fmt.Errorf("%w: facts that the cause %s does not keep", ErrInvalid, cause)
	}

	return &Applied{cause: cause, facts: kept}, nil
}

// agrees reports whether RecordApplied can keep the version and the job of kept
// with the cause c.
func (c ApplyCause) agrees(kept *AppliedFacts) bool {
	switch c {
	case ApplyCauseMissing:
		return kept.Version == "" && kept.Job == ""
	case ApplyCauseVersion:
		return kept.Version == ""
	case ApplyCausePrincipal, ApplyCauseKind:
		return kept.Version != ""
	case ApplyCauseAuth:
		// A job holds only with a job token, which is a known credential.
		return kept.Version != "" && kept.Job == ""
	case ApplyCauseID, ApplyCauseConflict:
		return true
	default:
		return false
	}
}

// RecordApplied returns the record of f for a request whose home is home. It
// always returns one: facts that NewApplied or CheckAppliedHome refuses give a
// record with the cause. So no fact keeps a revision in flight or fails a state
// write. With a cause, the record keeps the state version and the job when each
// one is valid by itself, and nothing of the writer. A job counts only with a
// job token or with NoWrite. The caller must match the job first.
func RecordApplied(home HomeKind, f AppliedFacts) *Applied {
	f.Subject = safeSubject(f.Subject)

	cause := f.check()
	if cause == "" && f.NoWrite && home == HomeGit {
		cause = ApplyCauseConflict
	}

	if cause != "" {
		return &Applied{cause: cause, facts: f.kept()}
	}

	return &Applied{cause: "", facts: f}
}

// kept returns the facts of f that hold when the others do not.
func (f *AppliedFacts) kept() AppliedFacts {
	var out AppliedFacts

	if validID(f.Version, MaxAppliedIDBytes) {
		out.Version = f.Version
	}

	if (f.NoWrite || f.Credential == identity.CredentialJobToken) && validID(string(f.Job), audit.MaxJobIDLen) {
		out.Job = f.Job
	}

	return out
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
	return validID(f.Version, MaxAppliedIDBytes) && validID(f.TokenID, MaxAppliedIDBytes) &&
		validID(string(f.Job), audit.MaxJobIDLen)
}

func validID(id string, limit int) bool { return len(id) <= limit && plain(id) }

// Facts returns the facts of a. When a has a cause, they have at most the state
// version and the job.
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
// fact has no change. The state version of an apply with no write is "none".
func (a *Applied) Changes() []audit.Change {
	f := &a.facts

	version := f.Version
	if f.NoWrite {
		version = "none"
	}

	var out []audit.Change

	for _, c := range [][2]string{
		{"apply-origin", string(a.Origin())},
		{"apply-cause", string(a.cause)},
		{"apply-state-version", version},
		{"apply-subject", f.Subject},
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

// CheckAppliedHome checks the apply a of a revision whose job is id against the
// home of its request. For a request in git, only a state write closes a
// write-back job, and each writer can make it, so it refuses an apply with no
// state write. For another request, only the job of the revision applies it, so
// it refuses a record that names another job. A record that names no job passes,
// because a record with a cause can miss the job.
func CheckAppliedHome(kind HomeKind, id job.ID, a *Applied) error {
	switch {
	case a == nil:
		return nil
	case kind == HomeGit && a.facts.NoWrite:
		return fmt.Errorf("%w: a request in git is applied by a state write", ErrInvalid)
	case kind != HomeGit && a.facts.Job != "" && a.facts.Job != id:
		return fmt.Errorf("%w: the apply names the job %q, and the job of the revision is %q",
			ErrInvalid, a.facts.Job, id)
	default:
		return nil
	}
}

// CheckRepeatedApply checks a second report of the end of a revision that ended.
// stored is how the revision was applied, or nil for another end. The report must
// give the same record: ErrConflict for another one, and ErrInvalid when only one
// of the two has a record. The entries e of the report must say the same as the
// record (CheckAppliedEntry), so the audit log cannot contradict the revision.
func CheckRepeatedApply(stored, given *Applied, e []audit.Entry) error {
	switch {
	case (stored == nil) != (given == nil):
		return fmt.Errorf("%w: a second report of an end says how the revision was applied, exactly as the first one",
			ErrInvalid)
	case stored != nil && *stored != *given:
		return fmt.Errorf("%w: the revision was applied in another way; read it again", ErrConflict)
	default:
		return CheckAppliedEntry(e, stored)
	}
}

// appliedKeyPrefix starts each key of Applied.Changes. No other change of an
// entry has it.
const appliedKeyPrefix = "apply-"

// CheckAppliedEntry checks that the entries of a write say how the revision was
// applied, and nothing else: one entry holds each of a.Changes, and no entry
// has another change whose key starts as theirs. For a nil a, no entry has such a
// key.
func CheckAppliedEntry(e []audit.Entry, a *Applied) error {
	var want []audit.Change
	if a != nil {
		want = a.Changes()
	}

	complete := a == nil

	for i := range e {
		found := 0

		for _, c := range e[i].Changes {
			if !strings.HasPrefix(strings.ToLower(c.Key), appliedKeyPrefix) {
				continue
			}

			if !slices.Contains(want, c) {
				return fmt.Errorf(
					"%w: an entry has a fact of the apply that is not in the record",
					audit.ErrInvalidEntry,
				)
			}

			found++
		}

		complete = complete || found == len(want)
	}

	if !complete {
		return fmt.Errorf("%w: no entry says how the revision was applied", audit.ErrInvalidEntry)
	}

	return nil
}
