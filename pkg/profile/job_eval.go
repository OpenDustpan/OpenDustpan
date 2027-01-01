package profile

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// jobRevision is one profile revision that a job reads.
type jobRevision struct {
	at      fixedProfile
	doc     *Document
	imports []jobImport
}

// granted returns the paths of the secrets that a job in phase gets.
func (r *jobRevision) granted(phase job.PhaseKind) map[string]bool {
	out := map[string]bool{}

	for i := range r.doc.leaves {
		if e := &r.doc.leaves[i].entry; e.Secret && grantsPhase(e, phase) {
			out[e.Path] = true
		}
	}

	return out
}

// jobImport is one import of a revision, in the order of the document.
type jobImport struct {
	reference string
	target    fixedProfile
}

func (p fixedProfile) key() revisionKey { return revisionKey{id: p.ID, number: p.Revision} }

// jobTrees are the computed values and exports of one revision, with those of
// its imports. levels is the number of levels of imports below it.
type jobTrees struct {
	values, exports *jobNode
	levels          int
}

// jobEval computes the revisions of one job. It reads no store.
type jobEval struct {
	svc       *Service
	revisions map[revisionKey]*jobRevision
	// secrets returns the text of each secret of a revision by path. It is nil
	// at the start of a job, which opens no secret.
	secrets func(ctx context.Context, rev *jobRevision) (map[string]string, error)
	// phase is the live phase of the job. It decides which secrets the job gets.
	phase job.PhaseKind
	done  map[revisionKey]*jobTrees
	path  []fixedProfile
	// budget is the size that the computed values may still take.
	budget int
	// work is what the merges and the expressions may still cost.
	work int
	// paths is the budget of the paths that the job stores, shared with the
	// loader. Each merge stores the paths of its source again.
	paths *pathBudget
	// derived is the number of texts that the expressions made from secrets.
	derived int
	// limit is the longest time of inTime.
	limit time.Duration
}

const (
	// MaxJobWork limits the work on the profiles of one job. Each expression costs
	// expressionWork, each value and each secret that it reads costs 1, and a merge costs 1 for
	// each key and value that it copies. The size of the results does not limit
	// this: an expression that reads a large map can give a small result, and a
	// chain of imports copies the same values at each level.
	MaxJobWork     = 1 << 20
	expressionWork = 256
	// jobComputeTime is the longest time that one start, or one open, computes
	// profiles.
	jobComputeTime = 15 * time.Second
)

// inTime runs work with the time limit of a job.
func (e *jobEval) inTime(ctx context.Context, work func(context.Context) error) error {
	limited, cancel := context.WithTimeout(ctx, e.limit)
	defer cancel()

	err := work(limited)
	if err != nil && limited.Err() != nil && ctx.Err() == nil && !errors.Is(err, namespace.ErrUnavailable) {
		return fmt.Errorf("%w: %w (compute limit %s)", ErrLimit, errJobTime, e.limit)
	}

	return err
}

// computeInTime is compute with the time limit of a job.
func (e *jobEval) computeInTime(ctx context.Context, roots []fixedProfile) (*jobTrees, error) {
	out := &jobTrees{values: newJobNode(), exports: newJobNode(), levels: 0}

	err := e.inTime(ctx, func(ctx context.Context) error {
		got, err := e.compute(ctx, roots)
		if err != nil {
			return err
		}

		out = got

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// pay takes cost from the work of the job.
func (e *jobEval) pay(cost int) error {
	e.work -= cost
	if e.work < 0 {
		return fmt.Errorf(
			"%w: the profiles of a job have too many values, imports and expressions to compute",
			ErrLimit,
		)
	}

	return nil
}

// compute merges the roots in order. Each root was computed in its own tree
// before, so no expression sees a value of another attachment.
func (e *jobEval) compute(ctx context.Context, roots []fixedProfile) (*jobTrees, error) {
	out := &jobTrees{values: newJobNode(), exports: newJobNode(), levels: 0}

	for _, root := range roots {
		got, err := e.revision(ctx, root)
		if err != nil {
			return nil, err
		}

		if err := e.merge(ctx, out, got, root.Name); err != nil {
			return nil, err
		}
	}

	return out, nil
}

// merge merges src into dst, and takes the size of src from the work of the job
// first.
func (e *jobEval) merge(ctx context.Context, dst, src *jobTrees, by Name) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("compute the profiles of a job: %w", err)
	}

	size := src.values.size() + src.exports.size()
	if err := e.pay(size); err != nil {
		return err
	}

	if err := e.paths.takeAll(size); err != nil {
		return err
	}

	if err := dst.values.merge(src.values, nil, by); err != nil {
		return err
	}

	return dst.exports.merge(src.exports, nil, by)
}

// revision computes the own tree of one revision: its imports in list order,
// then its own values, then its own exports.
//
// Defense in depth: the walk that found the revisions, and the save, refuse a
// cycle too. The checks of the cycle and of the depth stay, because the
// revisions of a running job come from a stored row.
func (e *jobEval) revision(ctx context.Context, at fixedProfile) (*jobTrees, error) {
	if slices.ContainsFunc(e.path, func(p fixedProfile) bool { return p.ID == at.ID }) {
		return nil, fmt.Errorf("%w: %s", ErrImportCycle, e.names(at))
	}

	if out := e.done[at.key()]; out != nil {
		return out, e.checkDepth(at, out.levels)
	}

	if err := e.checkDepth(at, 0); err != nil {
		return nil, err
	}

	rev := e.revisions[at.key()]
	if rev == nil {
		return nil, fmt.Errorf("%w: the job holds no revision %d of profile %s", ErrInvalid, at.Revision, at.Name)
	}

	out := &jobTrees{values: newJobNode(), exports: newJobNode(), levels: 0}
	e.path = append(e.path, at)

	for _, imp := range rev.imports {
		sub, err := e.revision(ctx, imp.target)
		if err != nil {
			return nil, err
		}

		if err := e.merge(ctx, out, sub, at.Name); err != nil {
			return nil, err
		}

		out.levels = max(out.levels, sub.levels+1)
	}

	e.path = e.path[:len(e.path)-1]

	if err := e.own(ctx, rev, out); err != nil {
		return nil, err
	}

	e.done[at.key()] = out

	return out, nil
}

func (e *jobEval) checkDepth(at fixedProfile, below int) error {
	if len(e.path)+below <= MaxOpenDepth {
		return nil
	}

	return fmt.Errorf("%w: imports are deeper than %d levels: %s", ErrLimit, MaxOpenDepth, e.names(at))
}

func (e *jobEval) names(last fixedProfile) string {
	out := make([]string, 0, len(e.path)+1)
	for _, p := range e.path {
		out = append(out, string(p.Name))
	}

	return strings.Join(append(out, string(last.Name)), " -> ")
}

// own adds the values and the exports of rev to out.
func (e *jobEval) own(ctx context.Context, rev *jobRevision, out *jobTrees) error {
	// A nil map means that the job opens no secret yet.
	var plain map[string]string

	if e.secrets != nil {
		opened, err := e.secrets(ctx, rev)
		if err != nil {
			return err
		}

		plain = map[string]string{}
		maps.Copy(plain, opened)
	}

	o := ownValues{eval: e, rev: rev, tree: out.values, pending: nil}
	if err := o.literals(plain); err != nil {
		return err
	}

	for _, p := range o.pending {
		if err := o.finish(ctx, p); err != nil {
			return err
		}
	}

	exports, err := ExportsFor(rev.doc, ConsumerLauncher)
	if err != nil {
		return fmt.Errorf("exports of profile %q: %w", rev.at.Name, err)
	}

	own := newJobNode()
	if err := o.exports(ctx, own, nil, map[string]any(exports)); err != nil {
		return err
	}

	return out.exports.merge(own, nil, rev.at.Name)
}

// ownValues computes the values of one revision on top of its imports.
type ownValues struct {
	eval    *jobEval
	rev     *jobRevision
	tree    *jobNode
	pending []*pendingValue
}

// The states of a pendingValue.
const (
	pendingNew = iota
	pendingActive
	pendingDone
)

// pendingValue is one own value that holds an expression.
type pendingValue struct {
	path   []string
	source any
	leaf   jobLeaf
	state  int
}

// literals puts each value with no expression into the tree. A nil plain means
// that the secrets are unknown. A secret that the phase does not get is unknown
// too, and so is each value that an expression makes from it.
func (o *ownValues) literals(plain map[string]string) error {
	for _, l := range o.rev.doc.leaves {
		path := splitJoined(l.entry.Path)
		leaf := jobLeaf{
			value:   l.entry.Value,
			marks:   jobMarks{secrets: nil, never: l.entry.NeverStore, seen: nil},
			final:   l.entry.Final,
			unknown: false,
			from:    o.rev.at,
		}

		if l.entry.Secret {
			text, found := plain[l.entry.Path]
			granted := grantsPhase(&l.entry, o.eval.phase)

			// Defense in depth: jobSecrets does not decrypt the secret of another
			// access. This check stays so that no reader of secrets can give one to
			// a job.
			if !granted {
				text = ""
			}

			if plain != nil && granted && !found {
				return fmt.Errorf("%w: profile %q has no secret at %s", ErrInvalid, o.rev.at.Name, l.entry.Path)
			}

			leaf.marks.put(&jobSecret{
				path: l.entry.Path, from: o.rev.at, access: l.entry.Access, text: text, derived: false, exact: false,
			})
			leaf.value, leaf.unknown = text, plain == nil || !granted
		} else if holdsExpression(l.entry.Value) {
			o.pending = append(
				o.pending,
				&pendingValue{path: path, source: l.entry.Value, leaf: leaf, state: pendingNew},
			)

			continue
		}

		if err := o.tree.put(path, &leaf); err != nil {
			return err
		}
	}

	return nil
}

// holdsExpression reports whether v is text with an expression, or a list or a
// map that holds one.
func holdsExpression(v any) bool {
	switch t := v.(type) {
	case string:
		return holdsTemplate(t)
	case []any:
		return slices.ContainsFunc(t, holdsExpression)
	case map[string]any:
		for _, item := range t {
			if holdsExpression(item) {
				return true
			}
		}
	default:
	}

	return false
}

// finish computes p, and first each own value that p reads. So the order of the
// keys in the document decides nothing, and an expression never reads the value
// of an import that the document replaces.
func (o *ownValues) finish(ctx context.Context, p *pendingValue) error {
	switch p.state {
	case pendingDone:
		return nil
	case pendingActive:
		return fmt.Errorf("%w: profile %q has a value that reads itself: %s",
			ErrReference, o.rev.at.Name, joinRef(p.path))
	default:
	}

	p.state = pendingActive

	leaf := p.leaf
	if err := o.fill(ctx, &leaf, p.source); err != nil {
		return err
	}

	p.state = pendingDone

	return o.tree.put(p.path, &leaf)
}

// fill computes source into leaf.
func (o *ownValues) fill(ctx context.Context, leaf *jobLeaf, source any) error {
	value, err := o.value(ctx, leaf, source)
	if err != nil {
		return err
	}

	leaf.value = value
	if leaf.unknown {
		leaf.value = nil
	}

	return nil
}

// value computes each expression in source and adds the marks to leaf.
func (o *ownValues) value(ctx context.Context, leaf *jobLeaf, source any) (any, error) {
	switch t := source.(type) {
	case string:
		if !holdsTemplate(t) {
			return t, nil
		}

		return o.template(ctx, leaf, t)
	case []any:
		out := make([]any, len(t))

		for i, item := range t {
			got, err := o.value(ctx, leaf, item)
			if err != nil {
				return nil, err
			}

			out[i] = got
		}

		return out, nil
	case map[string]any:
		out := make(map[string]any, len(t))

		for key, item := range t {
			got, err := o.value(ctx, leaf, item)
			if err != nil {
				return nil, err
			}

			out[key] = got
		}

		return out, nil
	default:
		return source, nil
	}
}

// template computes the expressions in text.
func (o *ownValues) template(ctx context.Context, leaf *jobLeaf, text string) (any, error) {
	var failed error

	out, err := renderTemplate(text, func(inner string) (any, error) {
		got, err := o.expression(ctx, leaf, inner)
		failed = err

		return got, err
	})
	if err != nil && failed == nil {
		// The error of the template quotes the text of the value, so it stays out.
		return nil, o.noCompute()
	}

	return out, err
}

// expression computes one expression against the own tree. It gives "" for an
// expression that reads an unknown value, and marks leaf as unknown.
func (o *ownValues) expression(ctx context.Context, leaf *jobLeaf, inner string) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("compute the profiles of a job: %w", err)
	}

	if err := o.eval.pay(expressionWork); err != nil {
		return nil, err
	}

	reads, err := o.eval.svc.evaluator.Reads(inner)
	if errors.Is(err, ErrLimit) {
		return nil, fmt.Errorf("%w: profile %q has an expression that is too large", ErrLimit, o.rev.at.Name)
	}

	if err != nil {
		// The error of the engine may quote the expression, so it stays out.
		return nil, o.noCompute()
	}

	unknown := false
	marks := noJobMarks()

	for _, ref := range reads {
		got, readErr := o.read(ctx, ref)
		if readErr != nil {
			return nil, readErr
		}

		marks.add(got.marks)

		unknown = unknown || got.unknown
	}

	leaf.marks.add(marks)

	if unknown {
		// Eval does not run here, so its refusal of another name does not either.
		if checkErr := o.eval.svc.evaluator.Check(ctx, inner); checkErr != nil {
			return nil, o.checkError(ctx, checkErr)
		}

		leaf.unknown = true

		return "", nil
	}

	// The expression sees only the paths whose marks count above. So a read that
	// Reads does not name finds no value, and no value can lose its mark.
	out, err := o.run(ctx, inner, o.tree.valuesAt(reads))
	if err != nil {
		return nil, err
	}

	if err := o.eval.spend(out.Value); err != nil {
		return nil, err
	}

	return out.Value, o.markDerived(leaf, inner, reads, marks, out.Value)
}

const (
	// slowRuns is how often an expression may reach the time limit of one run. On a
	// loaded server a small expression can reach it too.
	slowRuns = 3
	// busyWait is the time between two tries while no run is free.
	busyWait = 20 * time.Millisecond
)

// run computes inner. The runs of the server have one limit for all callers, so it
// waits for a free one: the load of others must not look like a wrong profile. It
// returns namespace.ErrUnavailable when none is free in the time of the job.
func (o *ownValues) run(ctx context.Context, inner string, values map[string]any) (Evaluation, error) {
	var none Evaluation

	for slow := 1; ; {
		out, err := o.eval.svc.evaluator.Eval(ctx, inner, values)

		switch {
		case err == nil:
			return out, nil
		case errors.Is(err, ErrEvaluatorBusy):
			select {
			case <-ctx.Done():
				return none, fmt.Errorf("%w: no run of an expression is free", namespace.ErrUnavailable)
			case <-time.After(busyWait):
			}
		case ctx.Err() != nil:
			// The request or the time of the job ended, and no rule refused it.
			return none, fmt.Errorf("compute the profiles of a job: %w", ctx.Err())
		case errors.Is(err, context.DeadlineExceeded) && slow < slowRuns:
			slow++
		case errors.Is(err, ErrUnfinished):
			return none, fmt.Errorf(
				"%w: profile %q has an expression that reached the time limit of a run %d times: make it simpler",
				ErrUnfinished, o.rev.at.Name, slowRuns,
			)
		default:
			// The error of the engine may quote a value, so it stays out.
			return none, o.noCompute()
		}
	}
}

// checkError returns the error of a start for the error err of a check. The error of
// the engine may quote the expression, so it stays out.
func (o *ownValues) checkError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("compute the profiles of a job: %w", ctxErr)
	}

	if errors.Is(err, ErrUnfinished) {
		return fmt.Errorf("%w: profile %q has an expression that reached the time limit: start the job again, "+
			"or make the expression simpler", ErrUnfinished, o.rev.at.Name)
	}

	return o.noCompute()
}

func (o *ownValues) noCompute() error {
	return fmt.Errorf("%w: profile %q has an expression that does not compute", ErrReference, o.rev.at.Name)
}

// spend takes the size of a computed value from the budget of the job, and
// returns ErrLimit when the budget ends. An expression can copy a value many
// times, so a small document could else make a value of any size.
func (e *jobEval) spend(value any) error {
	e.budget = spendValue(value, e.budget)
	if e.budget < 0 {
		return fmt.Errorf("%w: the computed values of a job have at most %d bytes", ErrLimit, MaxResultBytes)
	}

	return nil
}

// read finishes each own value that ref covers, and finds ref in the own tree.
func (o *ownValues) read(ctx context.Context, ref []string) (jobRead, error) {
	if err := o.eval.pay(1 + len(o.pending)/16); err != nil {
		return jobRead{}, err
	}

	for _, p := range o.pending {
		if !overlaps(p.path, ref) {
			continue
		}

		if err := o.finish(ctx, p); err != nil {
			return jobRead{}, err
		}
	}

	if err := o.eval.pay(o.tree.readCost(ref)); err != nil {
		return jobRead{}, err
	}

	got := o.tree.read(ref)
	if !got.exists {
		return jobRead{}, fmt.Errorf("%w: profile %q reads a path that is not in values: %s",
			ErrReference, o.rev.at.Name, joinRef(ref))
	}

	return got, nil
}

// exports computes the export v at path into tree. A map merges key by key.
func (o *ownValues) exports(ctx context.Context, tree *jobNode, path []string, v any) error {
	if m, ok := v.(map[string]any); ok && (len(m) > 0 || len(path) == 0) {
		for key, item := range m {
			if err := o.exports(ctx, tree, append(slices.Clone(path), key), item); err != nil {
				return err
			}
		}

		return nil
	}

	leaf := jobLeaf{
		value: nil, marks: noJobMarks(), final: false, unknown: false, from: o.rev.at,
	}
	if err := o.fill(ctx, &leaf, v); err != nil {
		return fmt.Errorf("%s: %w", exportPath(path...), err)
	}

	return tree.put(path, &leaf)
}
