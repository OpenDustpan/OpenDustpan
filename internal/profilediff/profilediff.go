// Package profilediff compares two revisions of one profile, or of two
// profiles of one namespace. It answers the change of the text and, for each
// path of a static secret, whether the path was added, removed or is on both
// sides. It tells whether a value changed only to a caller with profile:open
// on both sides, and it answers a secret value only with a reveal, which the
// profile service checks and records.
package profilediff

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"maps"
	"slices"

	"opendustpan.org/opendustpan/internal/textdiff"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

// ErrMissingDependency reports a Service with no profile service or no
// sealer.
var ErrMissingDependency = errors.New("missing dependency")

// Change says how the value of one secret path differs between the two
// revisions.
type Change string

// The changes of a secret path. Present is a path on both sides for a caller
// without profile:open on both sides: it tells nothing about the values, so
// that a caller who may write a secret but not open it cannot test a guess.
const (
	Unchanged Change = "unchanged"
	Changed   Change = "changed"
	Added     Change = "added"
	Removed   Change = "removed"
	Present   Change = "present"
)

// Side names one revision of a diff: a profile and a revision number or a
// tag. A Revision of 0 and no Tag is the newest revision.
type Side struct {
	Target   profile.Target
	Revision int
	Tag      profile.TagName
}

// Request is one diff. Reveal also answers the values of the secrets: the
// profile service checks profile:open and the fresh authentication with
// Fresh, and writes an audit entry of the kind reveal for each side.
type Request struct {
	From   Side
	To     Side
	Reveal bool
	Fresh  func() error
}

// SecretChange is the change of one secret path. From and To hold the values
// only when the request revealed them.
type SecretChange struct {
	Path   string
	Change Change
	From   *string
	To     *string
}

// Result is a diff. Text holds each line of both documents with " ", "-" or
// "+" in front, and is empty when the documents are equal. Secrets holds each
// secret path of either side, in path order.
type Result struct {
	From    profile.View
	To      profile.View
	Text    string
	Secrets []SecretChange
}

// Service computes diffs.
type Service struct {
	profiles *profile.Service
	sealer   profile.Sealer
}

// New returns a Service. It returns ErrMissingDependency for a nil profile
// service or sealer.
func New(profiles *profile.Service, sealer profile.Sealer) (*Service, error) {
	if profiles == nil || sealer == nil {
		return nil, fmt.Errorf("%w: profile service and sealer", ErrMissingDependency)
	}

	return &Service{profiles: profiles, sealer: sealer}, nil
}

// Diff compares the two sides of req. It needs profile:read on each side, and
// profile:open with a reveal. Without a reveal, it compares the secret values
// only when the caller holds profile:open on both sides; else each path on
// both sides is Present. The two sides must be in one namespace:
// profile.ErrInvalid.
func (s *Service) Diff(ctx context.Context, a *profile.Actor, req Request) (Result, error) {
	// Defense in depth: the handler names one namespace for both sides; this
	// check stays so that no caller compares profiles of two namespaces.
	if req.From.Target.Namespace != req.To.Target.Namespace {
		return Result{}, fmt.Errorf("%w: a diff compares profiles of one namespace", profile.ErrInvalid)
	}

	from, err := s.read(ctx, a, req, req.From)
	if err != nil {
		return Result{}, err
	}

	to, err := s.read(ctx, a, req, req.To)
	if err != nil {
		return Result{}, err
	}

	// A reveal compares the values that the reads revealed, and answers
	// them. With no reveal, the diff opens each sealed value in memory and
	// answers no value.
	var secrets []SecretChange

	switch {
	case req.Reveal:
		secrets = revealedChanges(&from, &to)
	default:
		if secrets, err = s.secretChanges(ctx, a, req, &from, &to); err != nil {
			return Result{}, err
		}
	}

	return Result{
		From: from, To: to, Text: textdiff.Unified(string(from.Revision.Document), string(to.Revision.Document)),
		Secrets: secrets,
	}, nil
}

func (s *Service) read(ctx context.Context, a *profile.Actor, req Request, side Side) (profile.View, error) {
	v, err := s.profiles.Read(ctx, a, side.Target, profile.ReadOptions{
		Fresh: req.Fresh, Revision: side.Revision, Tag: side.Tag, Reveal: req.Reveal,
	})
	if err != nil {
		return profile.View{}, fmt.Errorf("diff: %w", err)
	}

	return v, nil
}

// secretChanges answers the change of each secret path with no value. It
// compares the values only when the caller holds profile:open on both sides.
// Else it opens no value and answers Present for each path on both sides.
func (s *Service) secretChanges(
	ctx context.Context, a *profile.Actor, req Request, from, to *profile.View,
) ([]SecretChange, error) {
	compare, err := s.mayCompare(ctx, a, req)
	if err != nil {
		return nil, err
	}

	if !compare {
		return presentChanges(from, to)
	}

	return s.openedChanges(ctx, from, to)
}

// mayCompare reports whether the caller holds profile:open on both sides of
// req. An error of the check is an error: the diff fails closed.
func (s *Service) mayCompare(ctx context.Context, a *profile.Actor, req Request) (bool, error) {
	for _, side := range []Side{req.From, req.To} {
		ok, err := s.profiles.MayOpen(ctx, a, side.Target)
		if err != nil {
			return false, fmt.Errorf("diff: check profile:open: %w", err)
		}

		if !ok {
			return false, nil
		}
	}

	return true, nil
}

// presentChanges answers Added, Removed or Present for each secret path of
// from and to, from the documents alone: it opens no value.
func presentChanges(from, to *profile.View) ([]SecretChange, error) {
	before, err := secretPaths(from)
	if err != nil {
		return nil, err
	}

	after, err := secretPaths(to)
	if err != nil {
		return nil, err
	}

	out := compareAll(before, after)
	for i := range out {
		if out[i].Change == Unchanged || out[i].Change == Changed {
			out[i].Change = Present
		}
	}

	return out, nil
}

// secretPaths answers each static secret path of the document of v, with no
// value.
func secretPaths(v *profile.View) (map[string][]byte, error) {
	doc, err := profile.ParseDocument(v.Revision.Document)
	if err != nil {
		return nil, fmt.Errorf("stored revision %d of %s: %w", v.Revision.Number, v.Profile.Name, err)
	}

	secrets, err := doc.Secrets()
	if err != nil {
		return nil, fmt.Errorf("secrets of revision %d of %s: %w", v.Revision.Number, v.Profile.Name, err)
	}

	out := make(map[string][]byte, len(secrets))
	for _, sec := range secrets {
		out[sec.Path] = nil
	}

	return out, nil
}

// revealedChanges compares the values that the reads of from and to
// revealed, and answers each change with its values.
func revealedChanges(from, to *profile.View) []SecretChange {
	before, after := revealed(from), revealed(to)
	out := compareAll(before, after)
	addValues(out, before, after)

	return out
}

// openedChanges opens each sealed value of from and to in memory, compares
// the two values of each path in constant time, and answers each change with
// no value.
func (s *Service) openedChanges(ctx context.Context, from, to *profile.View) ([]SecretChange, error) {
	before, err := s.opened(ctx, from)
	if err != nil {
		return nil, err
	}

	defer wipe(before)

	after, err := s.opened(ctx, to)
	if err != nil {
		return nil, err
	}

	defer wipe(after)

	return compareAll(before, after), nil
}

// compareAll answers the change of each path of before and after, in path
// order, with no value.
func compareAll(before, after map[string][]byte) []SecretChange {
	paths := slices.Sorted(maps.Keys(before))
	for p := range after {
		if _, ok := before[p]; !ok {
			paths = append(paths, p)
		}
	}

	slices.Sort(paths)

	out := make([]SecretChange, 0, len(paths))

	for _, p := range paths {
		b, hadB := before[p]
		c, hasC := after[p]

		change := Unchanged

		switch {
		case !hadB:
			change = Added
		case !hasC:
			change = Removed
		case subtle.ConstantTimeCompare(b, c) != 1:
			change = Changed
		default:
			// The two values are equal.
		}

		out = append(out, SecretChange{Path: p, Change: change, From: nil, To: nil})
	}

	return out
}

// addValues sets the values of before and after on each change.
func addValues(changes []SecretChange, before, after map[string][]byte) {
	for i := range changes {
		if b, ok := before[changes[i].Path]; ok {
			v := string(b)
			changes[i].From = &v
		}

		if c, ok := after[changes[i].Path]; ok {
			v := string(c)
			changes[i].To = &v
		}
	}
}

// revealed answers the values that the read of v revealed, by path.
func revealed(v *profile.View) map[string][]byte {
	out := make(map[string][]byte, len(v.Secrets))
	for p, value := range v.Secrets {
		out[p] = []byte(value)
	}

	return out
}

// opened opens the sealed values of v under the data key of the profile of v,
// in memory, and answers them by path.
func (s *Service) opened(ctx context.Context, v *profile.View) (map[string][]byte, error) {
	out := map[string][]byte{}

	doc, err := profile.ParseDocument(v.Revision.Document)
	if err != nil {
		return nil, fmt.Errorf("stored revision %d of %s: %w", v.Revision.Number, v.Profile.Name, err)
	}

	secrets, err := doc.Secrets()
	if err != nil {
		return nil, fmt.Errorf("secrets of revision %d of %s: %w", v.Revision.Number, v.Profile.Name, err)
	}

	sealed := make([][]byte, 0, len(secrets))
	for _, sec := range secrets {
		sealed = append(sealed, sec.Sealed)
	}

	if len(sealed) == 0 {
		return out, nil
	}

	scope, err := secret.NewScope(v.Profile.Namespace, string(v.Profile.ID))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", profile.ErrInvalid, err)
	}

	values, err := s.sealer.Decrypt(ctx, scope, sealed)
	if err != nil {
		return nil, fmt.Errorf("open the secrets of %s for a diff: %w", v.Profile.Name, err)
	}

	for i, sec := range secrets {
		out[sec.Path] = values[i]
	}

	return out, nil
}

// wipe overwrites each value of m, so the plain text of a secret does not
// stay in memory after the diff.
func wipe(m map[string][]byte) {
	for _, v := range m {
		clear(v)
	}
}
