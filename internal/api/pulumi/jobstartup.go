package pulumi

import (
	"context"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// jobUserResponse is the answer of GET /api/user to a job token. It has a type
// of its own, so a new field of userResponse never reaches a job. GithubLogin and
// Name are both the ID of the job: the Pulumi CLI needs a name and shows it.
type jobUserResponse struct {
	GithubLogin   string                    `json:"githubLogin"`
	Name          string                    `json:"name"`
	Organizations []jobOrganizationResponse `json:"organizations"`
}

// jobOrganizationResponse is the organization of the job in jobUserResponse.
type jobOrganizationResponse struct {
	GithubLogin string `json:"githubLogin"`
	Name        string `json:"name"`
}

// jobOrganizationReader is the authorizer that names the organization of the job
// of a job token. identity.JobTokenRule implements it.
type jobOrganizationReader interface {
	JobOrganization(ctx context.Context, p identity.Principal) (namespace.Name, string, error)
}

// jobStartupAnswer returns the answer to a job token for the start-up read at
// path, and the item of the limit of the token that allows it. It returns no answer
// for a path that a job token may not read.
func jobStartupAnswer(path string, p identity.Principal, ns namespace.Name) (any, string) {
	name := ns.String()

	switch path {
	case "/api/user":
		return jobUserResponse{
			GithubLogin: p.JobID, Name: p.JobID,
			Organizations: []jobOrganizationResponse{{GithubLogin: name, Name: name}},
		}, identity.StartupReadUser
	case "/api/user/organizations/default":
		return defaultOrganizationResponse{
			GithubLogin: name,
			Messages:    []any{},
		}, identity.StartupReadDefaultOrganization
	default:
		return nil, ""
	}
}

// serveJobStartup answers a start-up read of the Pulumi CLI for a job token. The
// handler of a person never runs for a job token. A refusal answers 403 and
// writes a denied entry.
//
// Defense in depth: the rule of job tokens refuses caller:read, so a route of
// another scope answers no job token. This check of the path does not rely on it.
func (h *Handler) serveJobStartup(w http.ResponseWriter, r *http.Request, p identity.Principal, route Route) {
	ctx := r.Context()

	var (
		ns      namespace.Name
		grantID string
		err     error = &identity.DeniedError{
			Subject: p.Subject, Action: identity.ActionCallerRead, Object: identity.CallerObject(),
		}
	)

	if reader, ok := h.authz.(jobOrganizationReader); ok {
		ns, grantID, err = reader.JobOrganization(ctx, p)
	}

	// Defense in depth: the ID goes into a response header, and the authorizer
	// that names it is not trusted to give a valid ID.
	if err == nil && grantID != "" && !access.ValidGrantID(grantID) {
		err = access.ErrInvalidDiscoveryGrantID
	}

	answer, item := jobStartupAnswer(route.Path, p, ns)
	if err == nil && answer == nil {
		err = &identity.DeniedError{
			Subject: p.Subject, Action: identity.ActionCallerRead, Object: identity.CallerObject(),
		}
	}

	if err != nil {
		h.guard.Record(ctx, r, p, refusal.Denial{
			Action: identity.ActionCallerRead, Object: identity.CallerObject(), Reason: refusal.ReasonFor(err),
			ReasonWithin: nil, Window: 0,
		})
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set(identity.HeaderJobLimitItem, item)

	if grantID != "" {
		w.Header().Set(access.HeaderDiscoveryGrant, grantID)
	}

	h.writeJSON(ctx, w, http.StatusOK, answer)
}
