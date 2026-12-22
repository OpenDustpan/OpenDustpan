package profile

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var (
	// ErrRetracted reports a job that needs a retracted revision.
	ErrRetracted = errors.New("the profile revision is retracted")
	// ErrSecretVariable reports a secret in exports.variables. Each process of
	// a step can read its variables, so a secret goes into exports.files.
	ErrSecretVariable = errors.New("a variable of the profile holds a secret")
)

// authorityReader returns the principal of ns with the stable ID.
type authorityReader = func(ctx context.Context, ns namespace.Name, id string) (identity.Principal, error)

// fixedPin is one attachment at fixed revisions.
type fixedPin struct {
	Attachment AttachmentID
	// Object is the object of the attachment, with its stable ID.
	Object identity.Object
	// Authority is the stable ID of the principal.
	Authority string
	Root      fixedProfile
	Reads     []fixedRead
}

// fixedProfile is one revision of one profile. Name is the name at the start of
// the job, for people only.
type fixedProfile struct {
	ID       ID
	Name     Name
	Revision int
}

// fixedRead is one import of one profile.
type fixedRead struct {
	// By is the profile whose document holds the import.
	By ID
	// Reference is the import as the document names it, for example
	// "aws/prod@stable".
	Reference string
	Target    fixedProfile
}

// WithJobs gives the service what FixForUnit needs. Without it, FixForUnit
// fails. The function authority returns the principal with the stable ID, with
// its subject and its kind as they are now. It returns ErrAttachmentAuthority
// for a principal that is disabled, deleted or not known.
func WithJobs(
	attachments Attachments,
	authority func(ctx context.Context, ns namespace.Name, id string) (identity.Principal, error),
) Option {
	return func(o *options) { o.attachments, o.authority = attachments, authority }
}

// FixForUnit resolves the attachments that cover the unit to fixed revisions,
// in merge order. It decrypts nothing. No attachment answers nothing.
//
// It checks that each authority is live and still holds each action of an
// attach, and it computes what needs no secret, so that a job that cannot open
// its profiles does not start. It returns ErrAttachmentAuthority, ErrNotFound,
// ErrRetracted, ErrReference, ErrImportCycle, ErrProvider, ErrFinal,
// ErrNeverStore, ErrSecretVariable, ErrLimit, ErrInvalid, and
// ErrMissingDependency for a service with no WithJobs. An error names the
// attachment or the profile, and never a value.
func (s *Service) FixForUnit(ctx context.Context, unit identity.Object) ([]job.ProfilePin, error) {
	if s.attachments == nil || s.authority == nil {
		return nil, fmt.Errorf("%w: attachments and the reader of an authority", ErrMissingDependency)
	}

	found, err := s.attachments.AttachmentsFor(ctx, unit)
	if err != nil {
		return nil, fmt.Errorf("find the profiles of %s: %w", unit, err)
	}

	l := newJobLoader(s, unit.Namespace())

	fixed := make([]fixedPin, 0, len(found))
	roots := make([]fixedProfile, 0, len(found))

	for i := range found {
		pin, fixErr := l.fix(ctx, found[i])
		if fixErr != nil {
			return nil, fmt.Errorf("profile attachment %s: %w", found[i].ID(), fixErr)
		}

		fixed, roots = append(fixed, pin), append(roots, pin.Root)
	}

	for i := range fixed {
		if err = s.checkAuthority(ctx, l.ns, &fixed[i]); err != nil {
			return nil, fmt.Errorf("profile attachment %s: %w", fixed[i].Attachment, err)
		}
	}

	eval := jobEval{
		svc: s, revisions: l.revisions, secrets: nil, done: map[revisionKey]*jobTrees{}, path: nil,
		budget: MaxResultBytes, work: MaxJobWork, limit: jobComputeTime,
	}

	trees, err := eval.computeInTime(ctx, roots)
	if err != nil {
		return nil, err
	}

	if err := checkJobExports(trees.exports, unit.Tool()); err != nil {
		return nil, err
	}

	return pinsOf(unit, fixed)
}

// pinsOf returns the pins that a job of unit stores.
func pinsOf(unit identity.Object, fixed []fixedPin) ([]job.ProfilePin, error) {
	out := make([]job.ProfilePin, 0, len(fixed))

	for i := range fixed {
		f := &fixed[i]
		p := job.ProfilePinParams{
			Attachment: string(
				f.Attachment,
			),
			Authority: f.Authority,
			Object:    f.Object,
			Root:      f.Root.pinned(),
			Reads:     nil,
		}

		for _, r := range f.Reads {
			p.Reads = append(p.Reads, job.ProfilePinRead{
				By: string(r.By), Reference: r.Reference, Target: r.Target.pinned(),
			})
		}

		pin, err := job.NewProfilePin(p)
		if err != nil {
			return nil, fmt.Errorf("%w: profile attachment %s: %w", ErrInvalid, f.Attachment, err)
		}

		out = append(out, pin)
	}

	if err := job.CheckProfilePins(unit, out); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrLimit, err)
	}

	return out, nil
}

func (p fixedProfile) pinned() job.ProfileRevision {
	return job.ProfileRevision{ID: string(p.ID), Name: string(p.Name), Revision: p.Revision}
}

// checkAuthority fails with ErrAttachmentAuthority when the authority of f is
// not live, or lost an action of an attach.
func (s *Service) checkAuthority(ctx context.Context, ns namespace.Name, f *fixedPin) error {
	who, err := s.authority(ctx, ns, f.Authority)
	if err != nil {
		return fmt.Errorf("read the authority %s: %w", f.Authority, err)
	}

	if mayErr := s.authorityMay(ctx, who, f, identity.ActionUnitManage, f.Object); mayErr != nil {
		return mayErr
	}

	root, err := ObjectOf(ns, f.Root.ID)
	if err != nil {
		return err
	}

	if err := s.authorityMay(ctx, who, f, identity.ActionProfileAttach, root); err != nil {
		return err
	}

	checked := []ID{}

	for _, id := range append([]ID{f.Root.ID}, fixedIDs(f.Reads)...) {
		if slices.Contains(checked, id) {
			continue
		}

		checked = append(checked, id)

		obj, objErr := ObjectOf(ns, id)
		if objErr != nil {
			return objErr
		}

		if err := s.authorityMay(ctx, who, f, identity.ActionProfileOpen, obj); err != nil {
			return err
		}
	}

	return nil
}

func fixedIDs(reads []fixedRead) []ID {
	out := make([]ID, 0, len(reads))
	for i := range reads {
		out = append(out, reads[i].Target.ID)
	}

	return out
}

// authorityMay checks one action of the authority of f. An error of the check
// that is not a refusal fails too, with its own error.
func (s *Service) authorityMay(
	ctx context.Context, who identity.Principal, f *fixedPin, action identity.Action, obj identity.Object,
) error {
	err := s.authz.Authorize(ctx, who, action, obj)
	if err == nil {
		return nil
	}

	if errors.Is(err, identity.ErrDenied) {
		return fmt.Errorf("%w: %s needs %s on %s: re-authorize the attachment",
			ErrAttachmentAuthority, f.Authority, action, obj)
	}

	return fmt.Errorf("check %s of the authority %s: %w", action, f.Authority, err)
}

// importKey names one import: the profile whose document holds it, and its text.
type importKey struct {
	by        ID
	reference string
}

// jobLoader reads the revisions of one job.
type jobLoader struct {
	svc       *Service
	ns        namespace.Name
	revisions map[revisionKey]*jobRevision
	// target finds the revision that an import names.
	target func(ctx context.Context, by fixedProfile, rev Revision, ref reference) (ID, At, error)
	// named holds each import that the loader resolved, so that one import of
	// one profile names one revision in the whole job.
	named map[importKey]fixedProfile
}

// newJobLoader returns a loader that finds each import by its name now.
func newJobLoader(s *Service, ns namespace.Name) *jobLoader {
	l := &jobLoader{
		svc: s, ns: ns, revisions: map[revisionKey]*jobRevision{}, target: nil, named: map[importKey]fixedProfile{},
	}
	l.target = l.byName

	return l
}

// fix reads the revisions of one attachment.
func (l *jobLoader) fix(ctx context.Context, a Attachment) (fixedPin, error) {
	at := At{Number: 0, Tag: a.Tag()}
	if a.Tag() == TagLatest {
		at.Tag = ""
	}

	root, err := l.load(ctx, a.Profile(), at)
	if err != nil {
		return fixedPin{}, err
	}

	return fixedPin{
		Attachment: a.ID(), Object: a.Object(), Authority: a.Authority(), Root: root, Reads: l.reads(root),
	}, nil
}

// load reads the revision at of the profile id and each revision that it
// imports. It reads each revision once.
func (l *jobLoader) load(ctx context.Context, id ID, at At) (fixedProfile, error) {
	var none fixedProfile

	p, err := l.svc.store.Get(ctx, l.ns, RefByID(id))
	if err != nil {
		return none, fmt.Errorf("get profile %s: %w", id, err)
	}

	rev, err := l.svc.store.Revision(ctx, l.ns, id, at)
	if err != nil {
		return none, fmt.Errorf("read %s of %s: %w", describeAt(at), p.Name, err)
	}

	fixed := fixedProfile{ID: p.ID, Name: p.Name, Revision: rev.Number}
	if l.revisions[fixed.key()] != nil {
		return fixed, nil
	}

	if len(l.revisions) >= MaxOpenRevisions {
		return none, fmt.Errorf("%w: a job reads at most %d profile revisions", ErrLimit, MaxOpenRevisions)
	}

	if rev.Retracted != nil {
		return none, fmt.Errorf("%w: revision %d of profile %s: save a new revision or move the tag",
			ErrRetracted, rev.Number, p.Name)
	}

	doc, err := ParseDocument(rev.Document)
	if err != nil {
		return none, fmt.Errorf("stored revision %d of %s: %w", rev.Number, p.Name, err)
	}

	if unsupported := refuseUnsupported(doc, p.Name); unsupported != nil {
		return none, unsupported
	}

	out := &jobRevision{at: fixed, doc: doc, imports: nil}
	l.revisions[fixed.key()] = out

	imports := refCollector{out: nil}
	if err = imports.addImports(mapGet(doc.root, topImports)); err != nil {
		return none, fmt.Errorf("stored revision %d of %s: %w", rev.Number, p.Name, err)
	}

	for _, ref := range imports.out {
		target, targetErr := l.follow(ctx, fixed, rev, ref)
		if targetErr != nil {
			return none, fmt.Errorf("import %q of %s: %w", ref, p.Name, targetErr)
		}

		out.imports = append(out.imports, jobImport{reference: ref.String(), target: target})
	}

	return fixed, nil
}

// follow loads the revision that the import ref of rev names.
func (l *jobLoader) follow(ctx context.Context, by fixedProfile, rev Revision, ref reference) (fixedProfile, error) {
	id, at, err := l.target(ctx, by, rev, ref)
	if err != nil {
		return fixedProfile{}, err
	}

	got, err := l.load(ctx, id, at)
	if err != nil {
		return fixedProfile{}, err
	}

	l.named[importKey{by: by.ID, reference: ref.String()}] = got

	return got, nil
}

// byName finds the profile that an import names now. It must be the profile
// that the name gave at the save of rev.
func (l *jobLoader) byName(ctx context.Context, by fixedProfile, rev Revision, ref reference) (ID, At, error) {
	p, at, err := importTarget(rev, ref, func(name Name) (Profile, error) {
		return l.svc.store.Get(ctx, l.ns, RefByName(name))
	})
	if err != nil {
		return "", At{}, err
	}

	if got, ok := l.named[importKey{by: by.ID, reference: ref.String()}]; ok && got.ID == p.ID {
		return got.ID, At{Number: got.Revision, Tag: ""}, nil
	}

	return p.ID, at, nil
}

// reads returns each import below root, each once.
func (l *jobLoader) reads(root fixedProfile) []fixedRead {
	var out []fixedRead

	seen := map[revisionKey]bool{root.key(): true}

	for queue := []fixedProfile{root}; len(queue) > 0; queue = queue[1:] {
		for _, imp := range l.revisions[queue[0].key()].imports {
			read := fixedRead{By: queue[0].ID, Reference: imp.reference, Target: imp.target}
			if !slices.Contains(out, read) {
				out = append(out, read)
			}

			if !seen[imp.target.key()] {
				seen[imp.target.key()] = true
				queue = append(queue, imp.target)
			}
		}
	}

	return out
}

// refuseUnsupported refuses a document that a job cannot open yet. A job never
// leaves a part out in silence.
func refuseUnsupported(doc *Document, name Name) error {
	if block := providerBlockOf(doc); block != "" {
		return fmt.Errorf("%w: profile %q holds the provider block %q, which a job cannot run yet",
			ErrProvider, name, block)
	}

	if hasChecks(doc) {
		return fmt.Errorf("%w: profile %q holds checks, which a job cannot run yet", ErrInvalid, name)
	}

	imports := mapGet(doc.root, topImports)
	if imports == nil {
		return nil
	}

	for _, item := range imports.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}

		if merge := mapGet(item, "merge"); merge != nil && merge.Value != "true" {
			return fmt.Errorf("%w: profile %q imports %q with merge: false, which a job cannot read yet",
				ErrReference, name, importName(item))
		}
	}

	return nil
}
