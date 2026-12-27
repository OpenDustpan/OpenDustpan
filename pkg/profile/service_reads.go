package profile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// readsJob is the profile that a save writes and the reads of its document.
type readsJob struct {
	ns   namespace.Name
	id   ID
	name Name
	doc  *Document
	// before holds the reads of the revision that the save replaces. A
	// create has none.
	before []ID
}

// readTarget is a profile that a document reads, resolved at the save.
type readTarget struct {
	ref reference
	p   Profile
	// reads are the reads of the revision that ref names.
	reads []ID
}

// resolveReads checks each read of job.doc at the save and answers the IDs
// of the profiles that it reads, in ID order. Each read must name a live
// profile of the namespace and a revision of it that exists: a number or a
// tag of that profile. The caller needs profile:open on each profile
// that the revision reads and the revision before did not. The reads must
// not make a cycle back to the profile, and must not be deeper than
// MaxOpenDepth levels. Each refusal writes an audit entry.
func (s *Service) resolveReads(ctx context.Context, a *Actor, job readsJob) ([]ID, error) {
	refs, err := job.doc.references()
	if err != nil {
		return nil, err
	}

	if mergeErr := checkMergedImports(job.doc); mergeErr != nil {
		return nil, mergeErr
	}

	targets, err := s.resolveTargets(ctx, job, refs)
	if err != nil {
		return nil, s.refuseReads(ctx, a, job, audit.OutcomeFailure, err)
	}

	if openErr := s.requireNewReads(ctx, a, job, targets); openErr != nil {
		return nil, openErr
	}

	if graphErr := s.checkReadGraph(ctx, job, targets); graphErr != nil {
		// The path names profiles that the caller did not name.
		return nil, s.refuseReads(ctx, a, job, audit.OutcomeFailure,
			s.hideNames(ctx, a, job.ns, job.id, graphErr))
	}

	ids := make([]ID, 0, len(targets))

	for i := range targets {
		if !slices.Contains(ids, targets[i].p.ID) {
			ids = append(ids, targets[i].p.ID)
		}
	}

	slices.Sort(ids)

	return ids, nil
}

// resolveTargets resolves each read of refs. A read of the profile of job
// itself is a cycle.
func (s *Service) resolveTargets(ctx context.Context, job readsJob, refs []reference) ([]readTarget, error) {
	targets := make([]readTarget, 0, len(refs))

	for _, ref := range refs {
		if ref.Name == job.name {
			return nil, fmt.Errorf("%w: %s -> %s", ErrImportCycle, job.name, ref)
		}

		target, err := s.resolveRead(ctx, job.ns, ref)
		if err != nil {
			return nil, err
		}

		targets = append(targets, target)
	}

	return targets, nil
}

// requireNewReads checks profile:open for each read of targets that the
// revision before did not have. A denial writes an audit entry with the
// outcome denied, and a check that fails writes one with the outcome failure.
func (s *Service) requireNewReads(ctx context.Context, a *Actor, job readsJob, targets []readTarget) error {
	for i := range targets {
		target := &targets[i]
		if slices.Contains(job.before, target.p.ID) {
			continue
		}

		// The object of profile:open is the profile that the document
		// reads, so a grant on that profile or on its namespace allows it.
		err := s.requireProfile(ctx, a, job.ns, target.p.ID, identity.ActionProfileOpen)
		if err == nil {
			continue
		}

		// Fail closed: a check that cannot answer refuses the save, and the
		// audit log records the refusal with the outcome failure.
		if !errors.Is(err, identity.ErrDenied) {
			return s.refuseReads(ctx, a, job, audit.OutcomeFailure,
				fmt.Errorf("check profile:open on %s: %w", target.p.Name, err))
		}

		return s.refuseReads(ctx, a, job, audit.OutcomeDenied,
			fmt.Errorf("%w: %s %q is new in this revision and needs profile:open on %s",
				err, target.ref.Kind, target.ref, target.p.Name))
	}

	return nil
}

// resolveRead finds the live profile and the revision that ref names.
func (s *Service) resolveRead(ctx context.Context, ns namespace.Name, ref reference) (readTarget, error) {
	p, err := s.store.Get(ctx, ns, RefByName(ref.Name))
	if errors.Is(err, ErrNotFound) {
		return readTarget{}, fmt.Errorf("%w: %s %q: no profile %s exists in namespace %s",
			ErrInvalid, ref.Kind, ref, ref.Name, ns)
	}

	if err != nil {
		return readTarget{}, fmt.Errorf("get profile %s: %w", ref.Name, err)
	}

	at := At{Number: ref.Number(), Tag: ""}
	if at.Number == 0 && ref.At != "" {
		at.Tag = TagName(ref.At)
	}

	rev, err := s.store.Revision(ctx, ns, p.ID, at)
	if errors.Is(err, ErrNotFound) {
		return readTarget{}, fmt.Errorf("%w: %s %q: profile %s has no %s", ErrInvalid, ref.Kind, ref, p.Name,
			describeAt(at))
	}

	if err != nil {
		return readTarget{}, fmt.Errorf("read %s of %s: %w", describeAt(at), p.Name, err)
	}

	// Defense in depth: a tag never names a retracted revision, so only a
	// number reaches one; this check stays so that no read of a retracted
	// revision passes, whatever the store answers for a tag.
	if rev.Retracted != nil {
		return readTarget{}, fmt.Errorf("%w: %s %q: revision %d of profile %s is retracted", ErrInvalid, ref.Kind,
			ref, rev.Number, p.Name)
	}

	return readTarget{ref: ref, p: p, reads: rev.Reads}, nil
}

// checkReadGraph follows the reads from the profile of job: its own reads
// from the document, and the stored reads of each profile after it. A path
// back to the profile fails with ErrImportCycle, which names the path. A path
// of more than MaxOpenDepth levels fails with ErrLimit.
func (s *Service) checkReadGraph(ctx context.Context, job readsJob, targets []readTarget) error {
	w := readWalk{svc: s, ns: job.ns, root: job.id, path: []string{string(job.name)}, height: map[ID]int{}}

	for i := range targets {
		if _, err := w.visit(ctx, targets[i].p, targets[i].reads, 1); err != nil {
			return err
		}
	}

	return nil
}

// readWalk is one walk of checkReadGraph.
type readWalk struct {
	svc  *Service
	ns   namespace.Name
	root ID
	path []string
	// height holds, for each profile that the walk finished, the number of
	// levels of reads below it. A second path to the profile uses it, so
	// the walk reads each profile once.
	height map[ID]int
}

// visit walks the reads of p, which is depth levels below the saved profile,
// and answers the number of levels below p.
func (w *readWalk) visit(ctx context.Context, p Profile, reads []ID, depth int) (int, error) {
	if h, ok := w.height[p.ID]; ok {
		return h, w.checkDepth(p, depth+h)
	}

	if err := w.checkDepth(p, depth); err != nil {
		return 0, err
	}

	w.path = append(w.path, string(p.Name))
	defer func() { w.path = w.path[:len(w.path)-1] }()

	below := 0

	for _, id := range reads {
		h, err := w.step(ctx, id, depth)
		if err != nil {
			return 0, err
		}

		below = max(below, h)
	}

	w.height[p.ID] = below

	return below, nil
}

// step follows the read id of a profile depth levels below the saved
// profile, and answers the number of levels that it adds: 0 when the walk
// does not follow it.
func (w *readWalk) step(ctx context.Context, id ID, depth int) (int, error) {
	if id == w.root {
		return 0, fmt.Errorf("%w: %s", ErrImportCycle, strings.Join(append(w.path, w.path[0]), " -> "))
	}

	next, err := w.svc.store.Get(ctx, w.ns, RefByID(id))
	if errors.Is(err, ErrNotFound) {
		// A deleted profile reads nothing: the open of a profile that reads
		// it fails there.
		return 0, nil
	}

	if err != nil {
		return 0, fmt.Errorf("get profile %s: %w", id, err)
	}

	if slices.Contains(w.path, string(next.Name)) {
		// A cycle that does not pass through the saved profile is a cycle
		// of stored revisions. The open refuses it. The walk does not
		// follow it again.
		return 0, nil
	}

	rev, err := w.svc.store.Revision(ctx, w.ns, next.ID, At{Number: 0, Tag: ""})
	if errors.Is(err, ErrNotFound) {
		// A purge took the profile after the read above.
		return 0, nil
	}

	if err != nil {
		return 0, fmt.Errorf("read revision of %s: %w", next.Name, err)
	}

	h, err := w.visit(ctx, next, rev.Reads, depth+1)
	if err != nil {
		return 0, err
	}

	return h + 1, nil
}

// checkDepth fails with ErrLimit when depth is more than MaxOpenDepth. The
// error names the path to p.
func (w *readWalk) checkDepth(p Profile, depth int) error {
	if depth <= MaxOpenDepth {
		return nil
	}

	return fmt.Errorf("%w: imports are deeper than %d levels: %s", ErrLimit, MaxOpenDepth,
		strings.Join(append(slices.Clone(w.path), string(p.Name)), " -> "))
}

// refuseReads writes the audit entry of a save that the read checks refused,
// and answers err. The entry names the profile and the outcome, and never a
// value. If the entry cannot be written, it answers that fault with err as text
// only, so that the caller gets the fault and not a refusal with no entry.
func (s *Service) refuseReads(
	ctx context.Context, a *Actor, job readsJob, outcome audit.Outcome, err error,
) error {
	fence, fenceErr := s.fence(ctx, job.ns)
	if fenceErr != nil {
		return fmt.Errorf("record refused save of %s (%s): %w", job.name, err.Error(), fenceErr)
	}

	action := identity.ActionProfileWrite
	if outcome == audit.OutcomeDenied {
		action = identity.ActionProfileOpen
	}

	e := s.entry(a, record{
		ns: job.ns, action: action, id: job.id, name: job.name, rev: 0, kind: audit.KindChange, reason: "",
	})
	e.Outcome = outcome

	if _, appendErr := s.audit.Append(ctx, fence, e); appendErr != nil {
		return fmt.Errorf("record refused save of %s (%s): %w", job.name, err.Error(), appendErr)
	}

	return err
}

// describeAt names the revision that at names, for an error.
func describeAt(at At) string {
	if at.Tag != "" {
		return "tag " + string(at.Tag)
	}

	if at.Number == 0 {
		return "newest revision"
	}

	return "revision " + itoa(at.Number)
}
