package server

import (
	"context"
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// PathSetObjects is the part of GateConfig for the path sets of a scope.
type PathSetObjects interface {
	// PathSets returns the path sets stored at scope, ordered by ID.
	PathSets(ctx context.Context, scope gate.Scope) ([]gate.PathSet, error)
	// PathSet returns one path set of scope, or gate.ErrNotFound.
	PathSet(ctx context.Context, scope gate.Scope, id gate.ID) (gate.PathSet, error)
	// PutPathSet checks and stores p, and returns it with its new version.
	// reason is the reason of a change of a path set that a final gate reads.
	PutPathSet(ctx context.Context, p gate.PathSet, prev int64, reason string, e audit.Entry) (gate.PathSet, error)
	// DeletePathSet removes the path set ref at its version.
	DeletePathSet(ctx context.Context, ref gate.ObjectRef, reason string, e audit.Entry) error
}

// tagPathSets is the tag of the operations of the path sets.
const tagPathSets = "path-sets"

// noVersion is the If-Match value of a write that makes a new object.
const noVersion = `"0"`

// errPathSetVersionRequired is the answer of a write that names no version of a
// path set that exists.
var errPathSetVersionRequired = &codedError{
	status: http.StatusPreconditionRequired, code: errcode.RequestPreconditionRequired, args: nil,
	message: `the path set exists: send If-Match with the ETag of the last read, for example "1"`,
}

// pathSetBody is a path set on the wire. ID and Version are set on an answer:
// the path names the ID, and the If-Match header carries the expected version.
// Reason is read on a request only: the reason of a change of a path set that a
// final gate reads.
//
// Contract: never remove or rename these fields. The console reads only this
// API, and it updates on its own schedule.
type pathSetBody struct {
	ID      string   `json:"id,omitempty"`
	Globs   []string `json:"globs"`
	Reason  string   `json:"reason,omitempty"`
	Version int64    `json:"version,omitempty"`
}

// pathSetListBody is the answer of the list route of the path sets.
type pathSetListBody struct {
	PathSets []pathSetBody `json:"pathSets"`
}

func pathSetOf(p gate.PathSet) pathSetBody {
	return pathSetBody{ID: string(p.ID), Globs: p.Globs, Reason: "", Version: p.Version}
}

// listPathSets serves GET {scope}/path-sets. It lists the path sets stored at
// the scope, not those of a wider scope.
func (h *Handler) listPathSets(w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object) {
	h.serveObjectList(w, r, obj, func(ctx context.Context, scope gate.Scope) (any, error) {
		sets, err := h.gates.PathSets(ctx, scope)
		if err != nil {
			return nil, err
		}

		out := pathSetListBody{PathSets: make([]pathSetBody, 0, len(sets))}
		for i := range sets {
			out.PathSets = append(out.PathSets, pathSetOf(sets[i]))
		}

		return out, nil
	})
}

// readPathSet serves GET {scope}/path-sets/{id}.
func (h *Handler) readPathSet(w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object) {
	ctx := r.Context()

	scope, id, err := h.gateObjectKey(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	p, err := h.gates.PathSet(ctx, scope, id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("ETag", etag(p.Version))
	h.writeJSON(ctx, w, http.StatusOK, pathSetOf(p))
}

// writePathSet serves PUT {scope}/path-sets/{id}. It answers 200 with the
// stored path set. A new path set takes no If-Match, the version 0, or
// If-None-Match: *. A replace needs the version that it replaces.
func (h *Handler) writePathSet(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	serveGateSet(h, w, r, p, gateSet[gate.PathSet]{
		object: obj,
		put: func(w http.ResponseWriter, r *http.Request) (gate.PathSet, error) {
			return h.putPathSet(w, r, p, obj)
		},
		answer: pathSetAnswer,
		refuse: h.refuseGate,
	})
}

// putPathSet reads, checks and stores the path set of the request r.
func (h *Handler) putPathSet(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) (gate.PathSet, error) {
	ctx := r.Context()

	scope, id, err := h.gateObjectKey(r, obj)
	if err != nil {
		return gate.PathSet{}, err
	}

	var in pathSetBody
	if decodeErr := decodeGateBody(w, r, &in); decodeErr != nil {
		return gate.PathSet{}, decodeErr
	}

	if in.ID != "" {
		return gate.PathSet{}, errInvalidBody
	}

	want, sent, err := strictVersion(r)
	if err != nil {
		return gate.PathSet{}, err
	}

	set := gate.PathSet{Scope: scope, ID: id, Version: 0, Globs: in.Globs}

	stored, err := h.gates.PutPathSet(ctx, set, want.prev, in.Reason, gateEntry(r, p, obj))
	if err != nil {
		// A write that sent another version, or that only makes a new object,
		// answers as a gate does. The store compares the version in the
		// transaction of the write, so a race gets the same answers.
		if !sent && errors.Is(err, gate.ErrConflict) {
			err = errPathSetVersionRequired
		}

		return gate.PathSet{}, want.failure(err)
	}

	return stored, nil
}

// removePathSet serves DELETE {scope}/path-sets/{id}. It answers 204. It needs
// the version that it deletes. The query parameter reason holds the reason that
// the delete of a path set of a final gate needs.
func (h *Handler) removePathSet(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	h.serveGateRemove(w, r, p, gateRemove{
		object: obj, refuse: h.refuseGate,
		remove: func(r *http.Request) error { return h.deletePathSet(r, p, obj) },
	})
}

// deletePathSet deletes the path set of the request r.
func (h *Handler) deletePathSet(
	r *http.Request, p identity.Principal, obj identity.Object,
) error {
	ctx := r.Context()

	scope, id, err := h.gateObjectKey(r, obj)
	if err != nil {
		return err
	}

	version, sent, err := ifMatch(r)
	if err != nil {
		return err
	}

	if !sent {
		// The read tells a missing path set from a missing header.
		if _, err = h.gates.PathSet(ctx, scope, id); err == nil {
			err = errPathSetVersionRequired
		}

		return err
	}

	ref := gate.ObjectRef{Scope: scope, ID: id, Version: version}
	return h.gates.DeletePathSet(ctx, ref, queryOf(r).Get("reason"), gateEntry(r, p, obj))
}

// strictVersion returns what a put expects of a stored object whose replace needs
// its version, and whether the request said it. The version 0 means that the
// object must be new.
func strictVersion(r *http.Request) (putVersion, bool, error) {
	create, err := createOnly(r)
	if err != nil || create {
		return putVersion{prev: 0, create: create}, create, err
	}

	if apidesc.Header(r, "If-Match") == noVersion {
		return putVersion{prev: 0, create: false}, true, nil
	}

	v, sent, err := ifMatch(r)

	return putVersion{prev: v, create: false}, sent, err
}
