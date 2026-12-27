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
	// number is the number of the revision that ref names, and reads are its
	// reads.
	number int
	reads  []ID
}

// revision returns the revision of t.
func (t *readTarget) revision() readRevision {
	return readRevision{id: t.p.ID, number: t.number}
}

// readRevision is one revision of a profile.
type readRevision struct {
	id     ID
	number int
}

// saveReads gives a save the revisions that it reads, and reads each name and
// each profile once.
//
// The document may name at most MaxOpenRevisions revisions, and the saved one
// counts too, as in an open. A small document can name thousands of profiles, and
// each name costs two reads of the store. The reads of the named profiles do not
// count: their owners can change them, and must not block a save of this profile.
// The number of profiles in a namespace bounds them, and an open has its own
// limit.
type saveReads struct {
	svc *Service
	ns  namespace.Name
	// names holds the names of the document, at each name with its revision number
	// or tag, and revisions the revisions that they name.
	names     map[Name]bool
	at        map[nameAt]readTarget
	revisions map[readRevision]bool
	// newest holds the newest revision of each profile that the walk read, and gone
	// the profiles that do not exist any more.
	newest map[ID]readTarget
	gone   map[ID]bool
}

// nameAt is a profile name with a revision number or a tag.
type nameAt struct {
	name Name
	at   At
}

func newSaveReads(svc *Service, ns namespace.Name) *saveReads {
	return &saveReads{
		svc: svc, ns: ns, names: map[Name]bool{}, at: map[nameAt]readTarget{}, revisions: map[readRevision]bool{},
		newest: map[ID]readTarget{}, gone: map[ID]bool{},
	}
}

// checkRoom fails with ErrLimit when the document names used revisions besides
// the saved one, and that is too many.
func checkRoom(used int) error {
	if used < MaxOpenRevisions {
		return nil
	}

	return fmt.Errorf("%w: a document reads at most %d revisions, and its own one counts", ErrLimit, MaxOpenRevisions)
}

// target returns the live profile and the revision that ref names.
func (r *saveReads) target(ctx context.Context, ref reference) (readTarget, error) {
	key := nameAt{name: ref.Name, at: ref.at()}

	if target, ok := r.at[key]; ok {
		target.ref = ref

		return target, nil
	}

	// A new name is another profile, so it is another revision: the check comes
	// before the reads of the store.
	if !r.names[ref.Name] {
		if err := checkRoom(len(r.revisions) + 1); err != nil {
			return readTarget{}, err
		}
	}

	target, err := r.svc.resolveRead(ctx, r.ns, ref)
	if err != nil {
		return readTarget{}, err
	}

	r.names[ref.Name] = true
	r.at[key] = target
	r.revisions[target.revision()] = true

	return target, checkRoom(len(r.revisions))
}

// next returns the profile id with the reads of its newest revision. It reports
// false for a deleted or purged profile.
func (r *saveReads) next(ctx context.Context, id ID) (readTarget, bool, error) {
	if target, ok := r.newest[id]; ok || r.gone[id] {
		return target, ok, nil
	}

	p, err := r.svc.store.Get(ctx, r.ns, RefByID(id))
	if errors.Is(err, ErrNotFound) {
		r.gone[id] = true

		var none readTarget

		return none, false, nil
	}

	if err != nil {
		return readTarget{}, false, fmt.Errorf("get profile %s: %w", id, err)
	}

	rev, err := r.svc.store.Revision(ctx, r.ns, p.ID, At{Number: 0, Tag: ""})
	if errors.Is(err, ErrNotFound) {
		// A purge took the profile after the read above.
		r.gone[id] = true

		var none readTarget

		return none, false, nil
	}

	if err != nil {
		return readTarget{}, false, fmt.Errorf("read revision of %s: %w", p.Name, err)
	}

	target := readTarget{ref: reference{Name: p.Name, At: "", Kind: ""}, p: p, number: rev.Number, reads: rev.Reads}
	r.newest[id] = target

	return target, true, nil
}

// resolveReads checks each read of job.doc at the save and answers the IDs
// of the profiles that it reads, in ID order. Each read must name a live
// profile of the namespace and a revision of it that exists: a number or a
// tag of that profile. The caller needs profile:open on each profile
// that the revision reads and the revision before did not. The reads must
// not make a cycle back to the profile, must not be deeper than MaxOpenDepth
// levels, and the document must not name more than MaxOpenRevisions revisions.
// Each refusal writes an audit entry.
func (s *Service) resolveReads(ctx context.Context, a *Actor, job readsJob) ([]ID, error) {
	refs, err := job.doc.references()
	if err != nil {
		return nil, err
	}

	if mergeErr := checkMergedImports(job.doc); mergeErr != nil {
		return nil, mergeErr
	}

	reads := newSaveReads(s, job.ns)

	targets, err := resolveTargets(ctx, reads, job, refs)
	if err != nil {
		return nil, s.refuseReads(ctx, a, job, audit.OutcomeFailure, err)
	}

	if openErr := s.requireNewReads(ctx, a, job, targets); openErr != nil {
		return nil, openErr
	}

	if graphErr := checkReadGraph(ctx, reads, job, targets); graphErr != nil {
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
func resolveTargets(ctx context.Context, save *saveReads, job readsJob, refs []reference) ([]readTarget, error) {
	var targets []readTarget

	for _, ref := range refs {
		if ref.Name == job.name {
			return nil, fmt.Errorf("%w: %s -> %s", ErrImportCycle, job.name, ref)
		}

		target, err := save.target(ctx, ref)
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

	at := ref.at()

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

	return readTarget{ref: ref, p: p, number: rev.Number, reads: rev.Reads}, nil
}

// checkReadGraph follows the reads from the profile of job: its own reads
// from the document, and the stored reads of each profile after it. A path
// back to the profile fails with ErrImportCycle, which names the path. A path
// of more than MaxOpenDepth levels fails with ErrLimit.
func checkReadGraph(ctx context.Context, save *saveReads, job readsJob, targets []readTarget) error {
	w := readWalk{
		save: save, root: job.id, path: []string{string(job.name)},
		height: map[readRevision]int{}, onPath: map[readRevision]bool{},
	}

	for i := range targets {
		if _, err := w.visit(ctx, &targets[i], 1); err != nil {
			return err
		}
	}

	return nil
}

// readWalk is one walk of checkReadGraph.
type readWalk struct {
	save *saveReads
	root ID
	path []string
	// height holds, for each revision that the walk finished, the number of
	// levels of reads below it. A second path to the revision uses it, so
	// the walk follows each revision once. Another revision of the same
	// profile can have other reads.
	height map[readRevision]int
	// onPath holds the revisions of path. Another revision of a profile on the
	// path can have other reads, so the walk follows it.
	onPath map[readRevision]bool
}

// visit walks the reads of t, which is depth levels below the saved profile,
// and answers the number of levels below t.
func (w *readWalk) visit(ctx context.Context, t *readTarget, depth int) (int, error) {
	if h, ok := w.height[t.revision()]; ok {
		return h, w.checkDepth(t.p, depth+h)
	}

	if err := w.checkDepth(t.p, depth); err != nil {
		return 0, err
	}

	w.path = append(w.path, string(t.p.Name))
	w.onPath[t.revision()] = true

	defer func() {
		w.path = w.path[:len(w.path)-1]
		delete(w.onPath, t.revision())
	}()

	below := 0

	for _, id := range t.reads {
		h, err := w.step(ctx, id, depth)
		if err != nil {
			return 0, err
		}

		below = max(below, h)
	}

	w.height[t.revision()] = below

	return below, nil
}

// step follows the read id of a profile depth levels below the saved
// profile, and answers the number of levels that it adds: 0 when the walk
// does not follow it.
func (w *readWalk) step(ctx context.Context, id ID, depth int) (int, error) {
	if id == w.root {
		return 0, fmt.Errorf("%w: %s", ErrImportCycle, strings.Join(append(w.path, w.path[0]), " -> "))
	}

	next, live, err := w.save.next(ctx, id)
	if err != nil {
		return 0, err
	}

	if !live {
		// A deleted profile reads nothing: the open of a profile that reads
		// it fails there.
		return 0, nil
	}

	if w.onPath[next.revision()] {
		// A cycle that does not pass through the saved profile is a cycle
		// of stored revisions. The open refuses it. The walk does not
		// follow it again.
		return 0, nil
	}

	h, err := w.visit(ctx, &next, depth+1)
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
	action := identity.ActionProfileWrite
	if outcome == audit.OutcomeDenied {
		action = identity.ActionProfileOpen
	}

	e := s.entry(a, record{
		ns: job.ns, action: action, id: job.id, name: job.name, rev: 0, kind: audit.KindChange, reason: "",
	})
	e.Outcome = outcome

	if fault := s.writeRefusal(ctx, e); fault != nil {
		// The API answers a fault with a text that does not name the refusal, so
		// the log names it.
		s.warnNoRefusalEntry(ctx, action, outcome)

		return fmt.Errorf("record refused save of %s (%s): %w", job.name, err.Error(), fault)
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
