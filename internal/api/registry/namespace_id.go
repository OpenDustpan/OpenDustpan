package registry

import (
	"context"
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// NamespaceIDs reads the immutable namespace identity of a publish address.
type NamespaceIDs interface {
	NamespaceByID(ctx context.Context, id namespace.ID) (namespace.Namespace, error)
}

func publishID(r *http.Request) namespace.ID {
	if value := r.PathValue("namespace"); namespace.HasIDForm(value) {
		return namespace.ID(value)
	}

	return ""
}

var errNamespaceRead = errors.New("registry namespace lookup failed")

// A missing or inconsistent mapping goes to a server-scoped denial. Never
// authorize the server object as a substitute for the requested namespace.
func (h *Handler) resolvePublishNamespace(w http.ResponseWriter, r *http.Request) (identity.Object, error) {
	id := publishID(r)
	if id == "" {
		return resolveNamespace(w, r)
	}

	if h.namespaceIDs == nil {
		return identity.Object{}, errNamespaceRead
	}

	rec, err := h.namespaceIDs.NamespaceByID(r.Context(), id)
	if err != nil && !errors.Is(err, namespace.ErrNotFound) {
		return identity.Object{}, errNamespaceRead
	}

	name, parseErr := namespace.ParseName(rec.Name.String())
	if errors.Is(err, namespace.ErrNotFound) || rec.ID != id || errors.Is(parseErr, namespace.ErrInvalidName) {
		return identity.ServerObject(), nil
	}

	return h.checkPublishBinding(r, name, id)
}

func (h *Handler) checkPublishBinding(r *http.Request, name namespace.Name, id namespace.ID) (identity.Object, error) {
	current, err := h.namespaces.Get(r.Context(), name)
	if err != nil && !errors.Is(err, namespace.ErrNotFound) {
		return identity.Object{}, errNamespaceRead
	}

	if errors.Is(err, namespace.ErrNotFound) || current.ID != id || current.Name != name {
		return identity.ServerObject(), nil
	}

	return identity.NamespaceObject(name), nil
}

type authorizePublish func(*http.Request, identity.Principal, identity.Object) error

func (h *Handler) publishAuthorization(next authorizePublish) authorizePublish {
	return func(r *http.Request, p identity.Principal, obj identity.Object) error {
		if publishID(r) == "" {
			return next(r, p, obj)
		}

		if obj.Namespace() == "" {
			h.guard.Record(r.Context(), r, p, refusal.Denial{
				Action:       identity.ActionRegistryPublish,
				Object:       identity.ServerObject(),
				Reason:       refusal.ReasonFor(identity.ErrDenied),
				ReasonWithin: nil,
				Window:       0,
			})

			return identity.ErrDenied
		}

		if err := h.kit().CheckNamespaceAddress(r.Context(), r, p, obj.Namespace()); err != nil {
			return err
		}

		return next(r, p, obj)
	}
}
