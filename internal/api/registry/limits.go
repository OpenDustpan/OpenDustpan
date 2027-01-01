package registry

import (
	"context"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

type limitDocument struct {
	Value int64  `json:"value"`
	Unit  string `json:"unit"`
}

type limitsDocument struct {
	Request   limitDocument `json:"request"`
	Unpacked  limitDocument `json:"unpacked"`
	Files     limitDocument `json:"files"`
	File      limitDocument `json:"file"`
	Expansion limitDocument `json:"expansion"`
	Manifest  limitDocument `json:"manifest"`
	// UnusedFileAge is the age at which the registry sweep deletes a file that
	// no release uses.
	UnusedFileAge limitDocument `json:"unusedFileAge"`
}

func (h *Handler) limitsRoute(actions []identity.Action) Route {
	rt := h.readRoute(limitsPath, actions, h.limits)
	rt.Resolve = func(w http.ResponseWriter, r *http.Request) (identity.Object, error) {
		// Defense in depth: never echo a malformed namespace in the refusal.
		obj, err := resolveNamespace(w, r)
		if err != nil {
			return identity.Object{}, registry.ErrNotFound
		}
		return obj, nil
	}
	return rt
}

func (h *Handler) limits(w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object) {
	ctx := r.Context()
	// Defense in depth: after authorization, reject extra input without reading it.
	if r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
		h.writeError(ctx, w, problem.BadRequest(errcode.RegistryInvalid, "send the limits request without a body"))
		return
	}
	query := apidesc.QueryOf(r, operationLabels)
	if query.Err() != nil || len(query.Undeclared()) > 0 {
		h.writeError(
			ctx,
			w,
			problem.BadRequest(errcode.RequestInvalidQuery, "send the limits request without query parameters"),
		)
		return
	}
	l, err := h.service.Limits(ctx, obj.Namespace())
	if err != nil {
		h.writeError(ctx, w, err)
		return
	}
	const byteUnit = "bytes"
	h.writeJSON(ctx, w, http.StatusOK, limitsDocument{
		Request: limitDocument{l.RequestBytes(), byteUnit}, Unpacked: limitDocument{l.UnpackedBytes(), byteUnit},
		Files: limitDocument{l.Files(), "files"}, File: limitDocument{l.FileBytes(), byteUnit},
		Expansion: limitDocument{l.Expansion(), "ratio"}, Manifest: limitDocument{l.ManifestBytes(), byteUnit},
		UnusedFileAge: limitDocument{int64(registry.UnusedFileAge / time.Second), "seconds"},
	})
}

// writeLimitsError keeps the denial code and arguments. Only a missing grant
// gets the retry command. The command contains no part of the request.
func (h *Handler) writeLimitsError(ctx context.Context, w http.ResponseWriter, err error) {
	writer := problem.Writer{Logger: h.logger, KeepDenied: limitsDenial, Classify: classifyRegistry}
	writer.Write(ctx, w, err)
}

func limitsDenial(err error) (problem.Problem, bool) {
	if errcode.Forbidden(err) != errcode.AccessDenied {
		return problem.Pass()
	}

	p := problem.Writer{Logger: nil, KeepDenied: nil, Classify: nil}.Problem(err)
	p.Message = `Ask for registry:read on this namespace, then run printf 'Authorization: token %s\n' "$TOKEN" | curl -H @- "$URL/api/dustpan/v1/namespaces/$NS/registry/limits"`
	return p, true
}
