package writebacksvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/configedit"
	"opendustpan.org/opendustpan/internal/unitsettingssvc"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

const (
	// maxTotalBytes is the most bytes that the files of one job have together.
	maxTotalBytes = 4 << 20
)

// errNoChange means that the files have the values of the edits already.
var errNoChange = errors.New("the files have these values already")

// fileEdit is the edit of one file, with the path from the root of the
// repository.
type fileEdit struct {
	path string
	// name is the path as the request has it, from the directory of the unit.
	name   string
	format configedit.Format
	keys   map[string][]byte
	// old is the content at the base commit, or nil for a file that is not
	// there. The function changes sets it.
	old []byte
}

// edits are the checked edits of a job and the commit that they start from.
// Only newEdits makes it.
type edits struct {
	repo  string
	ref   string
	base  string
	files []fileEdit
}

// newEdits checks spec and returns its edits.
//
// Defense in depth: the start of the job makes the same checks. They stay so
// that a job row of another version, or a new caller, cannot make a commit
// that the rules refuse. This function does not rely on the start.
func newEdits(spec *job.Spec) (*edits, error) {
	if err := forge.ValidateCommitID(spec.Location.Revision); err != nil {
		return nil, fmt.Errorf("%w: a write-back needs a base commit", job.ErrInvalid)
	}

	return checkedEdits(spec)
}

// checkedEdits checks everything of spec but its base commit. It calls no Git
// host.
func checkedEdits(spec *job.Spec) (*edits, error) {
	switch {
	case spec.Executor != job.ExecutorWriteBack:
		return nil, fmt.Errorf("%w: the executor is not write-back", job.ErrInvalid)
	case spec.Operation != job.OperationApply:
		return nil, fmt.Errorf("%w: a write-back does apply only", job.ErrUnsupported)
	case spec.Delivery != job.DeliveryReviewRequest && spec.Delivery != job.DeliveryDirectPush:
		return nil, fmt.Errorf("%w: the delivery is not known", job.ErrInvalid)
	case spec.Location.Repository == "" || spec.Location.Ref == "":
		return nil, fmt.Errorf("%w: a write-back needs a repository and a branch", job.ErrInvalid)
	}

	editable := func(p string) bool { _, ok := formatFor(spec.Unit, p); return ok }
	if err := job.ValidateEdits(spec.Location.Directory, spec.Edits, editable); err != nil {
		return nil, err
	}

	e := &edits{
		repo: spec.Location.Repository, ref: spec.Location.Ref, base: spec.Location.Revision,
		files: make([]fileEdit, 0, len(spec.Edits)),
	}

	for _, f := range spec.Edits {
		format, _ := formatFor(spec.Unit, f.Path)
		if err := configedit.Check(format, f.Keys); err != nil {
			return nil, startError(fmt.Errorf("file %q: %w", f.Path, err))
		}

		e.files = append(e.files, fileEdit{
			path: path.Join(spec.Location.Directory, f.Path), name: f.Path, format: format, keys: f.Keys, old: nil,
		})
	}

	// The order of the files is part of the digest of the commit.
	slices.SortFunc(e.files, func(a, b fileEdit) int { return strings.Compare(a.path, b.path) })

	return e, nil
}

// formatFor returns the format of the file at p when it can hold the config of
// unit: a variables file for an OpenTofu workspace, and for a Pulumi stack only
// the settings file of this stack.
func formatFor(unit identity.Object, p string) (configedit.Format, bool) {
	format, ok := configedit.FormatOf(p)

	switch {
	case !ok:
		return 0, false
	case unit.Tool() == "opentofu" && format == configedit.FormatTofuVariables:
		return format, true
	case unit.Tool() == "pulumi" && format == configedit.FormatPulumiSettings &&
		slices.Contains(unitsettingssvc.DefaultFiles(unit), path.Base(p)):
		return format, true
	default:
		return 0, false
	}
}

// startError gives a config edit error the sentinel of the job service.
func startError(err error) error {
	if errors.Is(err, configedit.ErrInvalid) || errors.Is(err, configedit.ErrFile) ||
		errors.Is(err, configedit.ErrSecret) || errors.Is(err, errNoChange) {
		return fmt.Errorf("%w: %w", job.ErrInvalid, err)
	}

	return err
}

// reader returns a file of a commit, or nil when the commit does not have it.
type reader func(ctx context.Context, repo, commit, file string) ([]byte, error)

// readerOf returns the reader that asks host one time for each file.
func readerOf(host Reader) reader {
	return func(ctx context.Context, repo, commit, file string) ([]byte, error) {
		return read(ctx, host, repo, commit, file)
	}
}

// read returns the file at commit, or nil when the commit does not have it.
func read(ctx context.Context, host Reader, repo, commit, file string) ([]byte, error) {
	f, err := host.ReadFile(ctx, repo, commit, file, configedit.MaxFileBytes)
	if errors.Is(err, forge.ErrNotFound) {
		return nil, checkMissing(ctx, host, repo, commit, file)
	}

	if err != nil {
		return nil, fmt.Errorf("read the file %q: %w", file, err)
	}

	// An empty file is not a missing file.
	return append([]byte{}, f.Content...), nil
}

// checkMissing returns nil only when a directory of the commit does not have
// file. A Git host answers "not found" also for a repository that the credential
// cannot see. An edit of a file that is there would then replace all of it.
func checkMissing(ctx context.Context, host Reader, repo, commit, file string) error {
	want := forge.TreeFile

	for child := file; ; child, want = path.Dir(child), forge.TreeDir {
		dir := path.Dir(child)
		if dir == "." {
			dir = ""
		}

		entries, err := host.Tree(ctx, repo, commit, dir, forge.MaxTreeEntries)

		switch {
		case errors.Is(err, forge.ErrNotFound) && dir != "":
			continue
		case errors.Is(err, forge.ErrTooLarge):
			return fmt.Errorf("%w: the directory %q has more than %d entries, so the server cannot make the file %q",
				job.ErrInvalid, dir, forge.MaxTreeEntries, file)
		case err != nil:
			return fmt.Errorf("look for the file %q: %w", file, err)
		default:
			return checkAbsent(entries, path.Base(child), want, file)
		}
	}
}

// checkAbsent returns nil when entries does not have name.
func checkAbsent(entries []forge.TreeEntry, name string, want forge.TreeKind, file string) error {
	i := slices.IndexFunc(entries, func(e forge.TreeEntry) bool { return e.Name == name })

	switch {
	case i < 0:
		return nil
	case entries[i].Kind != want:
		return fmt.Errorf("%w: %q is not a regular file in directories", job.ErrInvalid, file)
	default:
		return forge.Unavailable(0, "the Git host lists a file that it does not give")
	}
}

// changes returns the new content of each file that the edits change, from the
// files at the base commit. It returns errNoChange when they change none.
func (e *edits) changes(ctx context.Context, get reader) ([]forge.FileChange, error) {
	var (
		out   []forge.FileChange
		total int
	)

	for i := range e.files {
		f := &e.files[i]

		old, err := get(ctx, e.repo, e.base, f.path)
		if err != nil {
			return nil, err
		}

		f.old = old

		// Each file has a limit too. This limit bounds the work of one start.
		total += len(old)
		if total > maxTotalBytes {
			return nil, fmt.Errorf("%w: the files of the edits have more than %d bytes", job.ErrInvalid, maxTotalBytes)
		}

		content, err := configedit.Apply(f.format, old, f.keys)
		if err != nil {
			return nil, fmt.Errorf("file %q: %w", f.path, err)
		}

		// A person who approves the job must be able to see the old values.
		if _, err = configedit.Values(f.format, old, slices.Collect(maps.Keys(f.keys))); err != nil {
			return nil, fmt.Errorf("file %q: %w", f.path, err)
		}

		if !bytes.Equal(old, content) {
			out = append(out, forge.FileChange{Path: f.path, Content: content, Delete: false})
		}
	}

	if len(out) == 0 {
		return nil, errNoChange
	}

	return out, nil
}

// checkStale compares the files at the commit head with the files that the
// function changes read. It returns a failure that names the file and the key
// when the value of an edited key is different. A direct push has no review, so
// for it each difference of a file is a failure.
func (e *edits) checkStale(ctx context.Context, get reader, head string, d job.Delivery) error {
	if head == e.base {
		return nil
	}

	for i := range e.files {
		f := &e.files[i]

		now, err := get(ctx, e.repo, head, f.path)
		if err != nil {
			return err
		}

		changed, err := configedit.Changed(f.format, f.old, now, slices.Collect(maps.Keys(f.keys)))
		if err != nil {
			return fmt.Errorf("file %q at the head of the branch: %w", f.path, err)
		}

		if len(changed) > 0 {
			return failure{fmt.Sprintf(
				"the key %q in the file %q changed on the branch after the job started. Send the edit again.",
				changed[0], f.path,
			)}
		}

		if d == job.DeliveryDirectPush && !bytes.Equal(f.old, now) {
			return failure{
				fmt.Sprintf("the file %q changed on the branch after the job started. Send the edit again.", f.path),
			}
		}
	}

	return nil
}

// change is the checked delivery of one job: the edits, and the one commit
// request that both Commit and FindCommit use. Only newChange makes it.
type change struct {
	edits   *edits
	request forge.CommitRequest
	since   time.Time
}

// newChange returns the delivery of j.
func newChange(ctx context.Context, get reader, j *job.Job, starter Starter) (*change, error) {
	ed, err := newEdits(&j.Spec)
	if err != nil {
		return nil, err
	}

	files, err := ed.changes(ctx, get)
	if err != nil {
		return nil, err
	}

	trailer := job.TrailerJob + ": " + string(j.ID)
	c := &change{
		edits: ed,
		request: forge.CommitRequest{
			Branch: ed.ref, NewBranch: false, Base: ed.base,
			Message: message(&j.Spec, ed, starter, trailer),
			Trailer: trailer, Author: author(starter), Changes: files,
		},
		since: searchSince(j),
	}

	if j.Spec.Delivery == job.DeliveryReviewRequest {
		c.request.Branch, c.request.NewBranch = branchOf(j.ID), true
	}

	return c, nil
}

// branchOf returns the branch of the review request of the job id.
func branchOf(id job.ID) string { return job.BranchPrefix + string(id) }

func (c *change) delivery() forge.Delivery { return forge.DeliveryOf(c.request) }

// review returns the review request of the commit.
func (c *change) review(j *job.Job) forge.ReviewRequest {
	return forge.ReviewRequest{
		Branch: c.request.Branch, Target: c.edits.ref, Title: title(&j.Spec),
		Body: "OpenDustpan made this review request for the job " + string(j.ID) + ".\n\n" + summary(c.edits),
	}
}
