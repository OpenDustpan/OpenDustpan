package pulumi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/dependency"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/trigger"
)

const (
	maxFollowerNames = 3
	// workspaceTool is the tool of the other kind of unit that can follow a
	// stack. A follower of a tool that is not known here removes all names.
	workspaceTool = "opentofu"
)

// Keep the names in the HTTP response only. The error and the refusal audit
// describe the original transaction even if a visibility check fails.
func (h *Handler) writeFollowerConflict(
	ctx context.Context,
	w http.ResponseWriter,
	p identity.Principal,
	ref stack.Ref,
	err error,
) bool {
	blocked, ok := errors.AsType[*dependency.DependentsError](err)
	if !ok || h.dependents == nil {
		return false
	}
	f := classify(err)
	if f.status != http.StatusConflict || f.code != errcode.TriggerDependents {
		return false
	}
	h.logRefusal(ctx, err)
	if names := h.followerNames(ctx, p, ref, blocked); len(names) > 0 {
		f.message += " Readable dependents: " + strings.Join(names, ", ") + "."
	}
	h.writeFailure(ctx, w, f)
	return true
}

func (h *Handler) followerNames(
	ctx context.Context,
	p identity.Principal,
	ref stack.Ref,
	blocked *dependency.DependentsError,
) []string {
	// Defense in depth: the manage check can cache membership and roles
	// before rollback. Read them again for each disclosure check, including
	// the final source check after the follower reads.
	ctx = access.WithoutRequestCache(ctx)
	source, followers := blocked.Source, blocked.Followers()
	// Defense in depth: the constructor of the refusal checks the followers,
	// and the store selects the source by the reference. This check relies on
	// neither, so a refusal of another unit gives no names.
	if len(followers) == 0 || int64(len(followers)) != blocked.Count || source.Namespace != ref.Namespace ||
		source.Tool != unitTool {
		return nil
	}
	obj, err := unitObject(ref)
	if err != nil || source.ID == "" {
		return nil
	}
	obj = obj.WithUnitID(source.ID)
	if identity.Probe(ctx, h.authz, p, identity.ActionUnitRead, obj) != nil {
		return nil
	}
	src := h.dependents(p)
	if !currentSource(ctx, src, source, obj.UnitName()) || !sameDeclarations(ctx, src.Edges, source, followers) {
		return nil
	}
	names := h.readableFollowers(ctx, p, src, followers)
	return h.confirmSource(ctx, p, obj, ref, names)
}

func (h *Handler) confirmSource(
	ctx context.Context,
	p identity.Principal,
	obj identity.Object,
	ref stack.Ref,
	names []string,
) []string {
	if len(names) == 0 || identity.Probe(ctx, h.authz, p, identity.ActionUnitRead, obj) != nil {
		return nil
	}
	// Defense in depth: a name can refer to a replacement after rollback. This
	// read of the stack does not rely on the graph checks before it.
	live, err := h.stacks.Get(ctx, ref)
	if err != nil || live.Ref != ref || live.ID.String() != obj.UnitID() {
		return nil
	}
	return names
}

// currentSource reports whether the source of the refusal is live, readable
// and still has the name of the request.
//
// Defense in depth: the caller authorizes the source by its stable ID, and
// confirmSource reads the stack again at the end. This check relies on
// neither, and it stops the follower reads for a stale source.
func currentSource(ctx context.Context, src graph.Sources, source graph.Unit, name string) bool {
	if src.Access == nil || src.Units == nil || src.Edges == nil {
		return false
	}
	units := []graph.Unit{source}
	allowed, err := src.Access.Readable(ctx, units)
	if err != nil || !allowed[source] {
		return false
	}
	facts, err := src.Units.Describe(ctx, units)
	return err == nil && !facts[source].Deleted && facts[source].Name == name
}

// Defense in depth: use later declarations only to reject stale evidence.
// A replacement can keep the same count. Never select names from these edges.
// This check does not rely on the check of the refusal shape or on the read
// checks of the source and the followers.
func sameDeclarations(ctx context.Context, reader graph.EdgeReader, source graph.Unit, followers []graph.Unit) bool {
	edges, err := reader.Edges(ctx, []graph.Unit{source}, graph.Downstream, time.Time{}, len(followers))
	if err != nil || len(edges) != len(followers) {
		return false
	}
	pending := make(map[graph.Unit]bool, len(followers))
	for _, u := range followers {
		pending[u] = true
	}
	for i := range edges {
		e := &edges[i]
		if e.Source != source || !pending[e.Dependent] || !declaredFollower(e) {
			return false
		}
		delete(pending, e.Dependent)
	}
	return true
}

// readableFollowers returns the names of the first live followers that the
// caller can read, at most maxFollowerNames. The count includes a follower in
// its recovery window, but the caller cannot open it, so the search goes past
// it. An error or a follower with no facts removes all names.
func (h *Handler) readableFollowers(
	ctx context.Context,
	p identity.Principal,
	src graph.Sources,
	followers []graph.Unit,
) []string {
	names := make([]string, 0, maxFollowerNames)
	for batch := range slices.Chunk(followers, graph.MaxBatch) {
		more, ok := h.namesOf(ctx, p, src, batch, maxFollowerNames-len(names))
		if !ok {
			return nil
		}
		if names = append(names, more...); len(names) == maxFollowerNames {
			break
		}
	}
	return names
}

// namesOf returns at most limit names of one batch, or false when it cannot
// check them.
func (h *Handler) namesOf(
	ctx context.Context,
	p identity.Principal,
	src graph.Sources,
	batch []graph.Unit,
	limit int,
) ([]string, bool) {
	allowed, err := src.Access.Readable(ctx, batch)
	if err != nil {
		return nil, false
	}
	visible := slices.DeleteFunc(slices.Clone(batch), func(u graph.Unit) bool { return !allowed[u] })
	if len(visible) == 0 {
		return nil, true
	}
	// The unit facts reader checks the stable ID, namespace, tool and tool
	// name syntax on each row. Resolve facts only for units in read scope.
	facts, err := src.Units.Describe(ctx, visible)
	if err != nil {
		return nil, false
	}
	names := make([]string, 0, limit)
	for _, u := range visible {
		f, ok := facts[u]
		if ok && f.Deleted {
			continue
		}
		if !ok || !h.canReadFollower(ctx, p, u, f.Name) {
			return nil, false
		}
		if names = append(names, f.Name); len(names) == limit {
			break
		}
	}
	return names, true
}

// canReadFollower reports whether p can read the follower u now.
//
// Defense in depth: the scope filter of Readable already removed the hidden
// followers. This check relies on neither that filter nor its data. It asks
// the authorizer for the one object whose name goes into the answer.
func (h *Handler) canReadFollower(ctx context.Context, p identity.Principal, u graph.Unit, name string) bool {
	obj, err := identity.UnitObject(u.Tool, u.Namespace, name)
	return err == nil && identity.Probe(ctx, h.authz, p, identity.ActionUnitRead, obj.WithUnitID(u.ID)) == nil
}

// declaredFollower reports whether e is a valid follows declaration.
//
// Defense in depth: the store writes only valid declarations and the edge
// reader selects them. This check relies on neither.
func declaredFollower(e *graph.Edge) bool {
	return (e.Dependent.Tool == unitTool || e.Dependent.Tool == workspaceTool) &&
		e.Kind == string(trigger.KindFollows) && e.Evidence == "declared" &&
		!e.Ambiguous && !e.LastSeen.IsZero()
}
