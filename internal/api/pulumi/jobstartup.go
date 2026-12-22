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

// jobStartup is the allowed answer to a start-up read of a job token.
type jobStartup struct {
	body any
	// item is the item of the limit of the token that allows the read.
	item string
	// grantID is the grant that opens the organization, or empty.
	grantID string
}

// decideJobStartup returns the answer to the job token p for the route, or the
// refusal.
//
// Defense in depth: the checks of the method, the job, the path, the organization
// and the grant ID do not rely on the authorizer, on the scope of the route or on
// the router, which also sends a HEAD request to a GET route.
func (h *Handler) decideJobStartup(
	ctx context.Context, method string, p identity.Principal, route Route,
) (jobStartup, error) {
	var none jobStartup

	denied := &identity.DeniedError{
		Subject: p.Subject, Action: identity.ActionCallerRead, Object: identity.CallerObject(),
	}

	reader, ok := h.authz.(jobOrganizationReader)
	if !ok || method != http.MethodGet || p.JobTokenID() == "" {
		return none, denied
	}

	ns, grantID, err := reader.JobOrganization(ctx, p)
	if err != nil {
		return none, err
	}

	if grantID != "" && !access.ValidGrantID(grantID) {
		return none, access.ErrInvalidDiscoveryGrantID
	}

	body, item := jobStartupAnswer(route.Path, p, ns)
	if body == nil || ns == "" {
		return none, denied
	}

	return jobStartup{body: body, item: item, grantID: grantID}, nil
}

// serveJobStartup answers a start-up read of the Pulumi CLI for a job token. The
// handler of a person never runs for a job token. A refusal answers 403 and
// writes a denied entry.
func (h *Handler) serveJobStartup(w http.ResponseWriter, r *http.Request, p identity.Principal, route Route) {
	ctx := r.Context()

	answer, err := h.decideJobStartup(ctx, r.Method, p, route)
	if err != nil {
		h.guard.Record(ctx, r, p, refusal.Denial{
			Action: identity.ActionCallerRead, Object: identity.CallerObject(), Reason: refusal.ReasonFor(err),
			ReasonWithin: nil, Window: 0,
		})
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set(identity.HeaderJobLimitItem, answer.item)

	if answer.grantID != "" {
		w.Header().Set(access.HeaderDiscoveryGrant, answer.grantID)
	}

	h.writeJSON(ctx, w, http.StatusOK, answer.body)
}
