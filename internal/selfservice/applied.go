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
)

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
	// version, and with what. An empty PrincipalKind is a principal with no
	// record, as identity.Principal has it. TokenID is empty for a credential
	// with no stored access token.
	Subject       string
	PrincipalKind identity.Kind
	Credential    identity.Credential
	TokenID       string
	// Job is the job of the job token of the write, or the job that succeeded
	// with NoWrite.
	Job job.ID
	// NoWrite is true for a job that succeeded and wrote no state version,
	// because its plan had no change. Then only Job is set.
	NoWrite bool
}

// Applied is how a revision was applied. Only NewApplied makes one, so each
// value has the facts that a reader needs. It does not change.
type Applied struct{ facts AppliedFacts }

// NewApplied returns the record of f, or ErrInvalid for facts that are not
// complete or that do not agree. It keeps the subject as ClipReason keeps a
// reason, at most MaxAppliedSubjectBytes: an identity provider can give any
// subject, and a refusal of it would keep the revision in flight.
func NewApplied(f AppliedFacts) (*Applied, error) {
	f.Subject = clip(f.Subject, MaxAppliedSubjectBytes)

	if err := f.checkTexts(); err != nil {
		return nil, err
	}

	if f.NoWrite {
		if f != noWrite(f.Job) || f.Job == "" {
			return nil, fmt.Errorf("%w: an apply with no state write names its job and nothing else", ErrInvalid)
		}

		return &Applied{facts: f}, nil
	}

	switch {
	case f.Version == "" || f.Subject == "":
		return nil, fmt.Errorf("%w: an apply names its state version and the principal that wrote it", ErrInvalid)
	case f.PrincipalKind != "" && !f.PrincipalKind.Known():
		return nil, fmt.Errorf("%w: principal kind %q of an apply", ErrInvalid, f.PrincipalKind)
	case !knownCredential(f.Credential):
		return nil, fmt.Errorf("%w: credential %q of an apply", ErrInvalid, f.Credential)
	case (f.Credential == identity.CredentialJobToken) != (f.Job != ""):
		return nil, fmt.Errorf("%w: the credential %q of an apply with the job %q", ErrInvalid, f.Credential, f.Job)
	default:
		return &Applied{facts: f}, nil
	}
}

func noWrite(id job.ID) AppliedFacts {
	return AppliedFacts{
		Version: "", Subject: "", PrincipalKind: "", Credential: "", TokenID: "", Job: id, NoWrite: true,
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

// checkTexts checks the IDs, which the server made.
func (f *AppliedFacts) checkTexts() error {
	for _, c := range []struct {
		what, text string
		limit      int
	}{
		{"state version", f.Version, MaxAppliedIDBytes},
		{"token ID", f.TokenID, MaxAppliedIDBytes},
		{"job ID", string(f.Job), audit.MaxJobIDLen},
	} {
		if len(c.text) > c.limit {
			return fmt.Errorf("%w: the %s of an apply has %d bytes, the limit is %d",
				ErrInvalid, c.what, len(c.text), c.limit)
		}

		if !utf8.ValidString(c.text) || ident.HasHidden(c.text) {
			return fmt.Errorf("%w: the %s of an apply holds a hidden character", ErrInvalid, c.what)
		}
	}

	return nil
}

// Facts returns the facts of a.
func (a *Applied) Facts() AppliedFacts { return a.facts }

// Origin returns the origin of the apply. It comes only from the credential
// that the server checked.
func (a *Applied) Origin() ApplyOrigin {
	switch {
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
		{"apply-state-version", version},
		{"apply-subject", subject},
		{"apply-principal-kind", string(f.PrincipalKind)},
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
