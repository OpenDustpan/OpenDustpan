package profile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// JobOpen is the input of OpenForJob. The server fills each field from the
// stored job and from the live claim, and never from the request.
type JobOpen struct {
	// Job is the ID of the job, Phase is its live phase, and Step is the name of
	// the step that asks.
	Job   string
	Phase job.PhaseKind
	Step  string
	// Unit is the unit of the job, with its stable ID.
	Unit identity.Object
	// Profiles are the pins of the job.
	Profiles []job.ProfilePin
}

// OpenForJob opens the profiles that a job fixed at its start, and returns what
// its step gets. It reads only the revisions of the pins. A new revision, a moved
// tag and a detach do not change the answer. A job with no pin gets nothing, and
// no entry.
//
// The phase decides which secrets the job gets. The method does not decrypt
// another one, and it leaves out each export that needs one.
//
// It checks again what the start checked: the pins, the authority of each
// attachment, the retraction of each revision, and each export, now with the
// values. It returns ErrAttachmentAuthority, ErrNotFound, ErrRetracted,
// ErrReference, ErrUnfinished, ErrImportCycle, ErrProvider, ErrFinal,
// ErrNeverStore, ErrSecretVariable, ErrLimit, ErrInvalid, and ErrMissingDependency for a service
// with no WithJobs. An error names the attachment, the profile or the export,
// and never a value.
//
// It writes one audit entry before it answers, also for a refusal. When the entry
// of an open cannot be written, it returns the error and no value.
//
// The caller checks the claim, the code location, the ref and the gates of the
// job. This method knows none of them.
func (s *Service) OpenForJob(ctx context.Context, a *Actor, in JobOpen) (JobValues, error) {
	if len(in.Profiles) == 0 {
		return noJobValues(), nil
	}

	ns := in.Unit.Namespace()

	fence, err := s.fence(ctx, ns)
	if err != nil {
		return noJobValues(), err
	}

	out := noJobValues()

	err = jobInTime(ctx, func(ctx context.Context) error {
		var openErr error

		out, openErr = s.openPins(ctx, in)

		return openErr
	})
	if err != nil {
		e := s.jobOpenEntry(a, in, nil)
		e.Outcome, e.Reason = jobOpenOutcome(err), jobOpenReason(err)

		// A runner that ends its request must not stop the entry of its refusal.
		kept, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusalEntryTime)
		defer cancel()

		return noJobValues(), s.refusedAt(kept, fence, e, err)
	}

	if _, err := s.audit.Append(ctx, fence, s.jobOpenEntry(a, in, out.Withheld)); err != nil {
		s.logger.ErrorContext(ctx, "profile open for a job: the audit entry was not written, so the job gets no value",
			slog.String("job", in.Job))

		return noJobValues(), fmt.Errorf("record the open for job %s: %w", in.Job, err)
	}

	return out, nil
}

// openPins opens the pins of in. It decrypts nothing before each authority
// passed.
func (s *Service) openPins(ctx context.Context, in JobOpen) (JobValues, error) {
	none := noJobValues()

	if s.attachments == nil || s.authority == nil {
		return none, fmt.Errorf("%w: attachments and the reader of an authority", ErrMissingDependency)
	}

	// Defense in depth: the start and the job store check the pins too. This
	// check stays because the pins of a running job come from a stored row.
	if err := job.CheckProfilePins(in.Unit, in.Profiles); err != nil {
		return none, fmt.Errorf("%w: the profiles of the job: %w", ErrInvalid, err)
	}

	ns := in.Unit.Namespace()
	l := newPinLoader(s, ns, in.Profiles)
	roots := make([]fixedProfile, 0, len(in.Profiles))

	for i := range in.Profiles {
		pin := fixedOf(in.Profiles[i].Params())
		if err := s.checkAuthority(ctx, ns, &pin); err != nil {
			return none, fmt.Errorf("profile attachment %s: %w", pin.Attachment, err)
		}

		if _, err := l.load(ctx, pin.Root.ID, At{Number: pin.Root.Revision, Tag: ""}); err != nil {
			return none, fmt.Errorf("profile attachment %s: %w", pin.Attachment, err)
		}

		roots = append(roots, pin.Root)
	}

	eval := jobEval{
		svc:       s,
		revisions: l.revisions,
		secrets:   s.jobSecrets(ns, in.Phase),
		phase:     in.Phase,
		done:      map[revisionKey]*jobTrees{},
		path:      nil,
		budget:    MaxResultBytes,
		work:      MaxJobWork,
		paths:     &l.paths,
		derived:   0,
		limit:     jobComputeTime,
	}

	out := none

	err := eval.inTime(ctx, func(ctx context.Context) error {
		trees, err := eval.compute(ctx, roots)
		if err != nil {
			return err
		}

		// Defense in depth: the start checked the exports with no secret. This check
		// stays because a value can have another type than the start could know, and
		// because the start of another version of the server may have other rules.
		if checkErr := checkJobExports(trees.exports, in.Unit.Tool()); checkErr != nil {
			return checkErr
		}

		out, err = eval.deliver(ctx, trees.exports, in.Unit.Tool())

		return err
	})
	if err != nil {
		return none, err
	}

	return out, nil
}

// importKey names one import: the profile whose document holds it, and its text.
type importKey struct {
	by        ID
	reference string
}

// newPinLoader returns a loader that finds each import in pins, and never by
// its name.
func newPinLoader(s *Service, ns namespace.Name, pins []job.ProfilePin) *jobLoader {
	l := newJobLoader(s, ns)
	fixed := map[importKey]job.ProfileRevision{}

	for i := range pins {
		for _, r := range pins[i].Params().Reads {
			fixed[importKey{by: ID(r.By), reference: r.Reference}] = r.Target
		}
	}

	l.target = func(_ context.Context, by fixedProfile, _ Revision, ref reference) (ID, At, error) {
		t, ok := fixed[importKey{by: by.ID, reference: ref.String()}]
		if !ok {
			return "", At{}, fmt.Errorf("%w: the job did not fix this import at its start", ErrInvalid)
		}

		return ID(t.ID), At{Number: t.Revision, Tag: ""}, nil
	}

	return l
}

func fixedOf(p job.ProfilePinParams) fixedPin {
	out := fixedPin{
		Attachment: AttachmentID(p.Attachment), Object: p.Object, Authority: p.Authority,
		Root: fixedRevision(p.Root), Reads: nil,
	}

	for _, r := range p.Reads {
		out.Reads = append(out.Reads, fixedRead{
			By: ID(r.By), Reference: r.Reference, Target: fixedRevision(r.Target),
		})
	}

	return out
}

func fixedRevision(r job.ProfileRevision) fixedProfile {
	return fixedProfile{ID: ID(r.ID), Name: Name(r.Name), Revision: r.Revision}
}

// jobSecrets returns the reader of the secrets of one revision that the phase of
// a job gets. It does not decrypt another secret. The data key is that of the
// profile that holds the secret.
func (s *Service) jobSecrets(
	ns namespace.Name, phase job.PhaseKind,
) func(context.Context, *jobRevision) (map[string]string, error) {
	return func(ctx context.Context, rev *jobRevision) (map[string]string, error) {
		plain := map[string]string{}

		secrets, err := rev.doc.Secrets()
		if err != nil {
			return nil, fmt.Errorf("secrets of profile %q: %w", rev.at.Name, err)
		}

		granted := rev.granted(phase)
		secrets = slices.DeleteFunc(secrets, func(secret Secret) bool { return !granted[secret.Path] })

		if len(secrets) == 0 {
			return plain, nil
		}

		sealed := make([][]byte, len(secrets))
		for i := range secrets {
			sealed[i] = secrets[i].Sealed
		}

		sc, err := scopeOf(ns, rev.at.ID)
		if err != nil {
			return nil, err
		}

		opened, err := s.sealer.Decrypt(ctx, sc, sealed)
		if err != nil {
			return nil, fmt.Errorf("open the secrets of profile %q: %w", rev.at.Name, err)
		}

		if len(opened) != len(sealed) {
			return nil, fmt.Errorf("%w: the sealer returned %d values for %d secrets of profile %q",
				ErrInvalid, len(opened), len(sealed), rev.at.Name)
		}

		for i := range secrets {
			plain[secrets[i].Path] = string(opened[i])
		}

		return plain, nil
	}
}

// jobOpenEntry makes the one audit entry of an open for a job. Its object is the
// unit, because one open can read the profiles of more than one attachment. It
// names each profile and revision, and each export that the phase does not get,
// and never a value.
func (s *Service) jobOpenEntry(a *Actor, in JobOpen, withheld []string) audit.Entry {
	e := s.entry(a, record{
		ns: in.Unit.Namespace(), action: identity.ActionProfileOpen, id: "", name: "", rev: 0,
		kind: audit.KindAccess, reason: "",
	})
	e.Object, e.ObjectID, e.JobID = in.Unit.String(), in.Unit.UnitID(), in.Job

	attachments, authorities := make([]string, 0, len(in.Profiles)), make([]string, 0, len(in.Profiles))
	read, seen := []string{}, map[string]bool{}

	for i := range in.Profiles {
		p := in.Profiles[i].Params()
		attachments, authorities = append(attachments, p.Attachment), append(authorities, p.Authority)

		for _, r := range in.Profiles[i].Revisions() {
			if name := r.Name + "@" + strconv.Itoa(r.Revision); !seen[r.ID+name] {
				seen[r.ID+name] = true
				read = append(read, name)
			}
		}
	}

	e.Changes = nil

	for _, c := range [][2]string{
		{"consumer", string(ConsumerLauncher)},
		{"phase", string(in.Phase)},
		{"step", in.Step},
		{"attachments", strings.Join(attachments, ",")},
		{"authorities", strings.Join(authorities, ",")},
		{"profiles", strings.Join(read, ",")},
		{"withheld", strings.Join(withheld, ",")},
	} {
		e.Changes = append(e.Changes, audit.Change{Key: c[0], Old: nil, New: c[1], Layer: "", TakesEffect: ""})
	}

	return e
}

// jobOpenOutcome returns the outcome of the entry of a refused open for a job:
// denied for a rule, and failure for a server that could not decide. An expression
// that did not finish is a failure, because the server can be slow.
func jobOpenOutcome(err error) audit.Outcome {
	if errors.Is(err, errJobTime) {
		return audit.OutcomeFailure
	}

	if reason := jobOpenReason(err); reason == jobOpenFailed || reason == jobOpenUnfinished {
		return audit.OutcomeFailure
	}

	return audit.OutcomeDenied
}

// jobOpenFailed is the reason of an open that failed with no rule against it.
const jobOpenFailed = "server-error"

// jobOpenUnfinished is the reason of an open with an expression that reached its
// time limit.
const jobOpenUnfinished = "unfinished"

// jobOpenReason returns the class of err for the audit entry. The text of an
// error stays out, because the entry holds no detail of a store.
func jobOpenReason(err error) string {
	for _, c := range []struct {
		is   error
		name string
	}{
		{ErrAttachmentAuthority, "attachment-authority"},
		{ErrRetracted, "retracted"},
		{ErrNotFound, "not-found"},
		{ErrFinal, "final"},
		{ErrNeverStore, "never-store"},
		{ErrSecretVariable, "secret-variable"},
		{ErrProvider, "provider"},
		{ErrImportCycle, "import-cycle"},
		{ErrReference, "reference"},
		{ErrUnfinished, jobOpenUnfinished},
		{ErrLimit, "limit"},
		{ErrInvalid, "invalid"},
	} {
		if errors.Is(err, c.is) {
			return c.name
		}
	}

	return jobOpenFailed
}
