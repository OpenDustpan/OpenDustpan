package profile

import (
	"fmt"
	"net/http"
	"strconv"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/profilediff"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

// diffSide names one revision of a diff.
type diffSide struct {
	Profile  string `json:"profile"`
	Name     string `json:"name"`
	Revision int    `json:"revision"`
}

// diffSecret is the change of one secret path. From and To hold the values
// only with showSecrets.
type diffSecret struct {
	Path   string  `json:"path"`
	Change string  `json:"change"`
	From   *string `json:"from,omitempty"`
	To     *string `json:"to,omitempty"`
}

// diffResponse is a diff of two revisions. Text holds each line of both
// documents with " ", "-" or "+" in front, and is empty when they are equal.
type diffResponse struct {
	From    diffSide     `json:"from"`
	To      diffSide     `json:"to"`
	Text    string       `json:"text"`
	Secrets []diffSecret `json:"secrets"`
}

// sideOf reads one revision of a diff: a number of 1 or more, latest or a
// tag name.
func sideOf(target profile.Target, raw, field string) (profilediff.Side, error) {
	side := profilediff.Side{Target: target, Revision: 0, Tag: ""}

	if raw == "" || raw == string(profile.TagLatest) {
		return side, nil
	}

	// A number must be written as Itoa writes it: no sign and no leading
	// zero. The check refuses another spelling and does not change it.
	if n, err := strconv.Atoi(raw); err == nil && n >= 1 && strconv.Itoa(n) == raw {
		side.Revision = n

		return side, nil
	}

	tag, err := profile.ParseTagName(raw)
	if err != nil {
		return side, problem.BadRequest(errcode.RequestInvalidQuery,
			field+" must be a revision number of 1 or more, latest or a tag name")
	}

	side.Tag = tag

	return side, nil
}

// diffRequest reads the query of a diff for the profile of the path.
func diffRequest(r *http.Request, obj identity.Object) (profilediff.Request, error) {
	var req profilediff.Request

	q := queryOf(r)

	if q.Get("from") == "" {
		return req, problem.BadRequest(errcode.RequestInvalidQuery,
			"from must name the revision to compare: a number, latest or a tag")
	}

	target, err := targetOf(r, obj)
	if err != nil {
		return req, err
	}

	other := target

	if raw := q.Get("toProfile"); raw != "" {
		ref, refErr := profile.ParseRef(raw)
		if refErr != nil {
			return req, refErr
		}

		other.Ref = ref
	}

	if req.From, err = sideOf(target, q.Get("from"), "from"); err != nil {
		return req, err
	}

	if req.To, err = sideOf(other, q.Get("to"), "to"); err != nil {
		return req, err
	}

	if raw := q.Get("showSecrets"); raw != "" {
		if req.Reveal, err = strconv.ParseBool(raw); err != nil {
			return req, problem.BadRequest(errcode.RequestInvalidQuery, "showSecrets must be true or false")
		}
	}

	return req, nil
}

// diff serves GET /profiles/{profile}/diff.
func (h *Handler) diff(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	req, err := diffRequest(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// A reveal needs a console session with a recent sign-in. The profile
	// service runs the check after profile:open, so a refused reveal writes
	// its entry.
	req.Fresh = func() error { return h.checkFresh(r) }

	a := actorOf(r, p)

	got, err := h.diffs.Diff(ctx, a, req)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// Defense in depth: the diff service answers present for a caller
	// without profile:open on both sides. This check stays so that a change
	// of the service cannot give such a caller a test of a guessed secret,
	// and it does not rely on the service.
	if !req.Reveal {
		compare, mayErr := h.mayCompare(r, a, req)
		if mayErr != nil {
			h.writeError(ctx, w, mayErr)

			return
		}

		if !compare {
			got.Secrets = withoutComparison(got.Secrets)
		}
	}

	if req.Reveal {
		w.Header().Set("Cache-Control", noStore)
	}

	resp := diffResponse{
		From: diffSide{
			Profile: string(got.From.Profile.ID), Name: string(got.From.Profile.Name),
			Revision: got.From.Revision.Number,
		},
		To: diffSide{
			Profile: string(got.To.Profile.ID), Name: string(got.To.Profile.Name), Revision: got.To.Revision.Number,
		},
		Text: got.Text, Secrets: make([]diffSecret, 0, len(got.Secrets)),
	}

	for _, c := range got.Secrets {
		resp.Secrets = append(resp.Secrets, diffSecret{Path: c.Path, Change: string(c.Change), From: c.From, To: c.To})
	}

	h.writeJSON(ctx, w, http.StatusOK, resp)
}

// mayCompare reports whether the caller of r holds profile:open on both sides
// of req.
func (h *Handler) mayCompare(r *http.Request, a *profile.Actor, req profilediff.Request) (bool, error) {
	for _, side := range []profilediff.Side{req.From, req.To} {
		ok, err := h.profiles.MayOpen(r.Context(), a, side.Target)
		if err != nil {
			return false, fmt.Errorf("check profile:open: %w", err)
		}

		if !ok {
			return false, nil
		}
	}

	return true, nil
}

// withoutComparison answers changes with each changed or unchanged path as
// present, and no value.
func withoutComparison(changes []profilediff.SecretChange) []profilediff.SecretChange {
	out := make([]profilediff.SecretChange, 0, len(changes))

	for _, c := range changes {
		if c.Change == profilediff.Changed || c.Change == profilediff.Unchanged {
			c.Change = profilediff.Present
		}

		c.From, c.To = nil, nil
		out = append(out, c)
	}

	return out
}
