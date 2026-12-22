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

const maxFollowerNames = 3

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
	if len(followers) == 0 || int64(len(followers)) != blocked.Count || source.Namespace != ref.Namespace ||
		source.Tool != unitTool {
		return nil
	}
	obj, err := unitObject(ref)
	if err != nil || source.ID == "" {
		return nil
	}
	obj = obj.WithUnitID(source.ID)
	if h.authz.Authorize(ctx, p, identity.ActionUnitRead, obj) != nil {
		return nil
	}
	src := h.dependents(p)
	if !currentSource(ctx, src, source, obj.UnitName()) || !sameDeclarations(ctx, src.Edges, source, followers) {
		return nil
	}
	names := h.readableFollowers(ctx, p, src, visibleUnits(ctx, src, followers))
	return h.confirmSource(ctx, p, obj, ref, names)
}

func (h *Handler) confirmSource(
	ctx context.Context,
	p identity.Principal,
	obj identity.Object,
	ref stack.Ref,
	names []string,
) []string {
	if len(names) == 0 || h.authz.Authorize(ctx, p, identity.ActionUnitRead, obj) != nil {
		return nil
	}
	// Defense in depth: a name can refer to a replacement after rollback.
	live, err := h.stacks.Get(ctx, ref)
	if err != nil || live.Ref != ref || live.ID.String() != obj.UnitID() {
		return nil
	}
	return names
}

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

func visibleUnits(ctx context.Context, src graph.Sources, followers []graph.Unit) []graph.Unit {
	var visible []graph.Unit
	for batch := range slices.Chunk(followers, graph.MaxBatch) {
		allowed, err := src.Access.Readable(ctx, batch)
		if err != nil {
			return nil
		}
		for _, u := range batch {
			if allowed[u] {
				visible = append(visible, u)
			}
			if len(visible) == maxFollowerNames {
				return visible
			}
		}
	}
	return visible
}

func (h *Handler) readableFollowers(
	ctx context.Context,
	p identity.Principal,
	src graph.Sources,
	visible []graph.Unit,
) []string {
	if len(visible) == 0 {
		return nil
	}
	// The unit facts reader checks the stable ID, namespace, tool and tool
	// name syntax on live rows. Resolve facts only for units in read scope.
	facts, err := src.Units.Describe(ctx, visible)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(visible))
	for _, u := range visible {
		f, ok := facts[u]
		if !ok || f.Deleted {
			return nil
		}
		obj, objErr := identity.UnitObject(u.Tool, u.Namespace, f.Name)
		if objErr != nil || h.authz.Authorize(ctx, p, identity.ActionUnitRead, obj.WithUnitID(u.ID)) != nil {
			return nil
		}
		names = append(names, f.Name)
	}
	return names
}

func declaredFollower(e *graph.Edge) bool {
	return (e.Dependent.Tool == unitTool || e.Dependent.Tool == "opentofu") &&
		e.Kind == string(trigger.KindFollows) && e.Evidence == "declared" &&
		!e.Ambiguous && !e.LastSeen.IsZero()
}
