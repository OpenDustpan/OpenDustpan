package pulumi

import (
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/holdername"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// The sentinels of the adapter that a black-box test passes to WriteError.
var (
	ErrInvalidBody       = errInvalidBody
	ErrContinuationToken = errContinuationToken
	ErrStackTagFilter    = errStackTagFilter
	ErrRevealPathTooLong = errRevealPathTooLong
	ErrSessionUpdate     = errSessionUpdate
	ErrSessionSecrets    = errSessionSecrets
)

// WriteError answers err with the error writer of a handler that holds only a
// logger that discards, so that a black-box test checks the answer of each
// error to a person without a store.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	h := new(Handler)
	h.logger = slog.New(slog.DiscardHandler)
	h.writeError(holdername.WithCaller(r.Context(), testPerson()), w, err)
}

// testPerson returns a caller with no mark of a job token.
func testPerson() identity.Principal {
	var p identity.Principal

	p.Subject = "user-1"

	return p
}

// CheckGitHead exposes the commit allowlist of the create handler to the
// black-box test.
func CheckGitHead(raw string) string {
	return acceptedGitHead(raw)
}

// ServeStackTags calls the handler of the tags without its route, so that a
// black-box test can give it a context and a principal that do not agree.
func (h *Handler) ServeStackTags(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	h.updateStackTags(w, r, p, obj)
}

// ServeCreateUpdate runs the create handler of kind with the principal of a job
// token, for the stack that the path values of r name. It goes past the route
// table, so that a black-box test sends a kind that no route has.
func ServeCreateUpdate(h *Handler, w http.ResponseWriter, r *http.Request, kind stack.UpdateKind) {
	obj, err := resolveGetStack(w, r)
	if err != nil {
		h.writeError(r.Context(), w, err)

		return
	}

	h.createUpdateHandler(kind)(w, r, identity.Principal{
		Subject: "tester", DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: identity.CredentialJobToken, JobID: "job-1",
	}, obj)
}
