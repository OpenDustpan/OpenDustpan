package writebacksvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/configedit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// viewTime is the most time that the reads of one view take together.
const viewTime = 30 * time.Second

// ActionViewEdits is the action of the audit entry of a view.
const ActionViewEdits = "job:view-edits"

// ErrBaseGone means that the Git host does not have the base commit of the job.
// The Git host gives the same answer when the connection cannot see the
// repository.
var ErrBaseGone = errors.New("the Git host does not have the base commit of the job, or the connection cannot " +
	"see the repository")

// ViewActions returns the actions that let a principal see the values of the
// edits of a job. One of them is enough: the principal may approve the job, or may
// start one like it.
func ViewActions() []identity.Action {
	return []identity.Action{identity.ActionUnitWriteBack, identity.ActionJobApprove}
}

// EditValue is one key of the edits of a job.
type EditValue struct {
	Path string
	Key  string
	// Before is the value at the base commit as JSON. It is nil when the file or
	// the key does not exist there, and when Secret is true. In Before and After, a
	// character that shows as nothing is a JSON escape.
	Before []byte
	// Secret reports whether the value at the base commit is encrypted.
	Secret bool
	// After is the new value as JSON. It is nil when the edit deletes the key.
	After []byte
}

// View is the edits of a job with their old and new values.
type View struct {
	BaseCommit string
	Values     []EditValue
}

// ViewRequest asks for the edits of Job.
type ViewRequest struct {
	Principal identity.Principal
	Job       *job.Job
	Fence     namespace.Fence
	// Entry has the caller and the facts of the request. The viewer sets the
	// action, the object, the outcome and the changes.
	Entry audit.Entry
}

// ViewerConfig holds the dependencies of a Viewer. Each is required.
type ViewerConfig struct {
	Authorizer identity.Authorizer
	Audit      Auditor
	Now        func() time.Time
	OpenHost   func(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (Reader, error)
}

// Viewer shows the values of the edits of one job to a person who may approve or
// start it.
type Viewer struct {
	cfg   ViewerConfig
	views *budget
	kept  *viewCache
}

// NewViewer returns a Viewer. It returns ErrConfig when a dependency is missing.
func NewViewer(cfg ViewerConfig) (*Viewer, error) {
	if cfg.Authorizer == nil || cfg.Audit == nil || cfg.Now == nil || cfg.OpenHost == nil {
		return nil, fmt.Errorf("%w: a dependency of the viewer is missing", ErrConfig)
	}

	return &Viewer{cfg: cfg, views: newBudget(viewsPerWindow, ErrTooManyViews), kept: newViewCache()}, nil
}

// View returns the edits of the job of req. It writes the audit entry first, so
// that no value leaves the server without a record. It then answers from memory
// when it read the same edits a short time before. The caller must not change the
// bytes of the view. It returns:
//
//   - identity.ErrDenied when the principal has none of ViewActions on the unit
//   - job.ErrNotFound for a job with no edits
//   - ErrTooManyViews when the views used the budget of the connection
//   - ErrBaseGone when the base commit is not in the repository
//   - job.ErrInvalid when the server cannot read a file at the base commit
//   - the errors of the Git host.
//
// No error has a value of an edit.
func (v *Viewer) View(ctx context.Context, req *ViewRequest) (View, error) {
	var none View

	// Defense in depth: the route checks these actions too. This check stays so
	// that a new caller cannot read a value without them.
	if err := AuthorizeView(ctx, v.cfg.Authorizer, req.Principal, req.Job.Spec.Unit); err != nil {
		return none, err
	}

	if len(req.Job.Spec.Edits) == 0 {
		return none, fmt.Errorf("%w: the job has no edits", job.ErrNotFound)
	}

	e, err := newEdits(&req.Job.Spec)
	if err != nil {
		return none, err
	}

	entry := viewEntry(req)
	if _, err = v.cfg.Audit.Append(ctx, req.Fence, entry); err != nil {
		return none, fmt.Errorf("record the view of the edits: %w", err)
	}

	key, err := viewKeyOf(req.Job)
	if err != nil {
		return none, err
	}

	if kept, ok := v.kept.get(key, v.cfg.Now()); ok {
		return kept, nil
	}

	out, err := v.fetch(ctx, req, e, entry)
	if err != nil {
		return none, err
	}

	v.kept.put(key, out, v.cfg.Now())

	return out, nil
}

// fetch reads the old values from the Git host.
func (v *Viewer) fetch(ctx context.Context, req *ViewRequest, e *edits, entry audit.Entry) (View, error) {
	var none View

	ns, connection := req.Job.Spec.Unit.Namespace(), req.Job.Spec.Location.Connection
	if err := v.views.take(connectionKey(ns, connection), v.cfg.Now()); err != nil {
		return none, err
	}

	ctx, cancel := context.WithTimeout(ctx, viewTime)
	defer cancel()

	host, err := v.cfg.OpenHost(ctx, entry, ns, connection)
	if err != nil {
		return none, fmt.Errorf("open the Git host connection: %w", err)
	}

	return e.view(ctx, host)
}

// AuthorizeView returns nil when p has one of ViewActions on unit. An error that
// is not a refusal ends the check, so a failed read never counts as a refusal of
// one action only. A job token never sees a value, also with a grant: a job does
// not approve an edit. An access limit records each refusal of an action, so
// a limit on the first action leaves a record also when the second one allows the
// view.
func AuthorizeView(ctx context.Context, authz identity.Authorizer, p identity.Principal, unit identity.Object) error {
	if p.Credential == identity.CredentialJobToken {
		return fmt.Errorf("%w: a job token cannot see the edits of a job", identity.ErrDenied)
	}

	var denied error

	for _, action := range ViewActions() {
		err := authz.Authorize(ctx, p, action, unit)
		if err == nil {
			return nil
		}

		if !errors.Is(err, identity.ErrDenied) {
			return fmt.Errorf("authorize the view of the edits: %w", err)
		}

		// Each refusal stays, so that the answer names an access limit.
		denied = errors.Join(denied, err)
	}

	return denied
}

func (e *edits) view(ctx context.Context, host Reader) (View, error) {
	var none View

	out := View{BaseCommit: e.base, Values: nil}
	total := 0

	for i := range e.files {
		f := &e.files[i]

		// The function read answers nil for a file that is not in the commit.
		// Without this difference, a lost commit would show each key as a new one.
		old, err := read(ctx, host, e.repo, e.base, f.path)
		if errors.Is(err, forge.ErrNotFound) {
			return none, ErrBaseGone
		}

		if err != nil {
			return none, err
		}

		total += len(old)
		if total > maxTotalBytes {
			return none, fmt.Errorf("%w: the files of the edits have more than %d bytes", job.ErrInvalid, maxTotalBytes)
		}

		keys := slices.Sorted(maps.Keys(f.keys))

		before, err := configedit.Values(f.format, old, keys)
		if err != nil {
			return none, startError(fmt.Errorf("file %q: %w", f.path, err))
		}

		for _, k := range keys {
			was := before[k]
			out.Values = append(out.Values, EditValue{
				Path: f.name, Key: k, Before: was.JSON, Secret: was.Secret, After: newValue(f.keys[k]),
			})
		}
	}

	return out, nil
}

// newValue returns the new value of a key, or nil for a delete.
func newValue(raw []byte) []byte {
	if string(bytes.TrimSpace(raw)) == "null" {
		return nil
	}

	return configedit.Visible(raw)
}

func viewEntry(req *ViewRequest) audit.Entry {
	e := req.Entry
	e.Namespace = req.Job.Spec.Unit.Namespace()
	e.Action, e.Kind, e.Outcome = ActionViewEdits, audit.KindToolOperation, audit.OutcomeSuccess
	if req.Principal.ActsAsPerson() {
		e.Kind = audit.KindReveal
	}

	e.Object, e.ObjectID = req.Job.Spec.Unit.String(), req.Job.Spec.Unit.UnitID()
	e.Changes = []audit.Change{changeOf("job", string(req.Job.ID))}

	return e
}
