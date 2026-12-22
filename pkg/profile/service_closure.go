package profile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// ReadClosure returns each profile that the revision at of the profile id
// imports or reads with profiles[...], and each profile that those revisions
// read, each once, in ID order. It leaves the profile id out. It follows each
// read to the revision that the document names, as an open does.
//
// It calls check for each profile of the answer, once, before it reads a revision
// of it, and answers the error of check. So a caller that may not open an imported
// profile learns nothing about its content, also not from an error of the walk. The
// caller of ReadClosure checks the profile id itself.
//
// It returns ErrNotFound for a profile or a
// revision that does not exist, ErrReference for a read that names no live
// profile or another profile than at the save, ErrInvalid for a retracted
// revision, ErrImportCycle, and ErrLimit above MaxOpenDepth levels or
// MaxOpenRevisions revisions.
func (s *Service) ReadClosure(
	ctx context.Context, ns namespace.Name, id ID, at At, check func(context.Context, Profile) error,
) ([]Profile, error) {
	root, err := s.store.Get(ctx, ns, RefByID(id))
	if err != nil {
		return nil, fmt.Errorf("get profile %s: %w", id, err)
	}

	w := closureWalk{
		svc: s, ns: ns, height: map[revisionKey]int{}, path: nil, found: map[ID]Profile{},
		named: map[Name]Profile{}, numbers: map[closureRead]int{}, check: check, checked: map[ID]bool{id: true},
	}
	if _, err = w.visit(ctx, root, at); err != nil {
		return nil, err
	}

	delete(w.found, id)

	out := make([]Profile, 0, len(w.found))
	for id := range w.found {
		out = append(out, w.found[id])
	}

	slices.SortFunc(out, func(a, b Profile) int { return strings.Compare(string(a.ID), string(b.ID)) })

	return out, nil
}

// revisionKey names one revision of one profile.
type revisionKey struct {
	id     ID
	number int
}

// closureRead names one read of one profile: a number, a tag or the newest
// revision.
type closureRead struct {
	id ID
	at At
}

// maxClosureReads is the largest number of different reads of one walk. A
// revision has many tags, so the number of revisions does not limit the reads.
const maxClosureReads = 4 * MaxOpenRevisions

// closureWalk is one walk of ReadClosure.
type closureWalk struct {
	svc *Service
	ns  namespace.Name
	// height holds the levels of reads below each finished revision, so a
	// second path to it costs no read and still counts its depth.
	height map[revisionKey]int
	// path is the profiles from the root to the current one.
	path  []Profile
	found map[ID]Profile
	// named and numbers hold what the walk read, so that it reads each profile
	// and each revision once, and one name gives one revision in the walk.
	named   map[Name]Profile
	numbers map[closureRead]int
	// check decides whether the caller may open a profile, and checked holds the
	// profiles that passed it.
	check   func(context.Context, Profile) error
	checked map[ID]bool
}

// visit walks the reads of the revision at of p, and answers the number of
// levels below it.
func (w *closureWalk) visit(ctx context.Context, p Profile, at At) (int, error) {
	if slices.ContainsFunc(w.path, func(q Profile) bool { return q.ID == p.ID }) {
		return 0, fmt.Errorf("%w: %s", ErrImportCycle, w.names(p))
	}

	read := closureRead{id: p.ID, at: at}

	// A cycle check came first, so a number that is known and finished needs no
	// store.
	if number, ok := w.numbers[read]; ok {
		if below, done := w.height[revisionKey{id: p.ID, number: number}]; done {
			return below, w.checkDepth(p, below)
		}
	}

	if len(w.numbers) >= maxClosureReads {
		return 0, fmt.Errorf("%w: the imports name more than %d revisions and tags", ErrLimit, maxClosureReads)
	}

	rev, err := w.svc.store.Revision(ctx, w.ns, p.ID, at)
	if err != nil {
		return 0, fmt.Errorf("read %s of %s: %w", describeAt(at), p.Name, err)
	}

	w.numbers[read] = rev.Number
	key := revisionKey{id: p.ID, number: rev.Number}

	below, done := w.height[key]
	if done {
		return below, w.checkDepth(p, below)
	}

	if depthErr := w.checkDepth(p, 0); depthErr != nil {
		return 0, depthErr
	}

	if len(w.height)+len(w.path) >= MaxOpenRevisions {
		return 0, fmt.Errorf("%w: an open reads at most %d revisions", ErrLimit, MaxOpenRevisions)
	}

	if retractErr := refuseRetracted(rev, p.Name); retractErr != nil {
		return 0, retractErr
	}

	w.path = append(w.path, p)
	below, err = w.reads(ctx, p, rev)
	w.path = w.path[:len(w.path)-1]

	if err != nil {
		return 0, err
	}

	w.height[key] = below
	w.found[p.ID] = p

	return below, nil
}

// reads visits each read of the document of rev, and answers the number of
// levels that they add.
func (w *closureWalk) reads(ctx context.Context, p Profile, rev Revision) (int, error) {
	doc, err := ParseDocument(rev.Document)
	if err != nil {
		return 0, fmt.Errorf("stored revision %d of %s: %w", rev.Number, p.Name, err)
	}

	refs, err := doc.references()
	if err != nil {
		return 0, fmt.Errorf("stored revision %d of %s: %w", rev.Number, p.Name, err)
	}

	levels := 0

	for _, ref := range refs {
		target, at, readErr := importTarget(rev, ref, func(name Name) (Profile, error) { return w.get(ctx, name) })
		if readErr != nil {
			return 0, fmt.Errorf("%s %q of %s: %w", ref.Kind, ref, p.Name, readErr)
		}

		if !w.checked[target.ID] {
			if readErr = w.check(ctx, target); readErr != nil {
				return 0, fmt.Errorf("%s %q of %s: %w", ref.Kind, ref, p.Name, readErr)
			}

			w.checked[target.ID] = true
		}

		below, readErr := w.visit(ctx, target, at)
		if readErr != nil {
			return 0, readErr
		}

		levels = max(levels, below+1)
	}

	return levels, nil
}

// importTarget finds the live profile that ref names, through get. The save of
// rev resolved each name to an ID. A name that now belongs to another ID is refused, so a
// profile that someone made again under the name never takes the place of the
// first one.
func importTarget(rev Revision, ref reference, get func(Name) (Profile, error)) (Profile, At, error) {
	p, err := get(ref.Name)
	if errors.Is(err, ErrNotFound) {
		return Profile{}, At{}, fmt.Errorf("%w: no profile %s exists", ErrReference, ref.Name)
	}

	if err != nil {
		return Profile{}, At{}, fmt.Errorf("get profile %s: %w", ref.Name, err)
	}

	if !slices.Contains(rev.Reads, p.ID) {
		return Profile{}, At{}, fmt.Errorf(
			"%w: the name %s belonged to another profile when revision %d was saved: save a new revision",
			ErrReference, ref.Name, rev.Number,
		)
	}

	at := At{Number: ref.Number(), Tag: ""}
	if at.Number == 0 && ref.At != "" {
		at.Tag = TagName(ref.At)
	}

	return p, at, nil
}

// get returns the live profile name, from the store the first time.
func (w *closureWalk) get(ctx context.Context, name Name) (Profile, error) {
	if p, ok := w.named[name]; ok {
		return p, nil
	}

	p, err := w.svc.store.Get(ctx, w.ns, RefByName(name))
	if err != nil {
		return Profile{}, fmt.Errorf("read profile %s: %w", name, err)
	}

	w.named[name] = p

	return p, nil
}

// checkDepth fails with ErrLimit when p, with below levels under it, is more
// than MaxOpenDepth levels below the root.
func (w *closureWalk) checkDepth(p Profile, below int) error {
	if len(w.path)+below <= MaxOpenDepth {
		return nil
	}

	return fmt.Errorf("%w: imports are deeper than %d levels: %s", ErrLimit, MaxOpenDepth, w.names(p))
}

// names is the path from the root to p, for an error.
func (w *closureWalk) names(p Profile) string {
	out := make([]string, 0, len(w.path)+1)
	for i := range w.path {
		out = append(out, string(w.path[i].Name))
	}

	return strings.Join(append(out, string(p.Name)), " -> ")
}
