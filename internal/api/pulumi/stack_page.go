package pulumi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/pagetoken"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// stackPageSize is the number of stacks in one answer of GET
// /api/user/stacks. The Pulumi CLI reads the next page while the answer
// holds a continuationToken.
const stackPageSize = 500

// errContinuationToken reports a continuationToken that does not decode, or
// that another query made. classify maps it to 400.
var errContinuationToken = errors.New(
	"continuationToken does not belong to this query: start again without it",
)

// continuationWire is the opaque continuation token of the stack list, as
// base64url JSON. It holds the key of the last stack of the page and a
// fingerprint of the query, so a token of another query answers 400.
type continuationWire struct {
	Namespace   string `json:"n"`
	Project     string `json:"p"`
	Stack       string `json:"s"`
	Fingerprint string `json:"f"`
}

// errStackTagFilter reports a tag filter of the stack list that is not valid.
// classify maps it to 400.
var errStackTagFilter = errors.New("the tag filter of the stack list is not valid")

// stackListQuery is one request of the stack list: the namespaces to read,
// the project filter, the tag filter, and the organization query value. The
// token fingerprint holds all but the namespaces.
type stackListQuery struct {
	organization string
	project      stack.ProjectName
	tag          *stack.TagFilter
	namespaces   []namespace.Name
}

// fingerprint returns a short digest of the query values that select the
// stacks, so a token works only for the query that made it. A query with no
// tag filter has the same digest as before the tag filter existed.
func (q stackListQuery) fingerprint() string {
	in := "organization=" + q.organization + "\nproject=" + q.project.String()

	if q.tag != nil {
		in += "\ntagName=" + strconv.Quote(q.tag.Name)

		if q.tag.HasValue {
			in += "\ntagValue=" + strconv.Quote(q.tag.Value)
		}
	}

	return pagetoken.Fingerprint(in)
}

// stackTagFilter reads the tag filter of the stack list from query. The
// Pulumi CLI sends tagName alone for "--tag name" and tagName with tagValue
// for "--tag name=value". ok is false when query has no tagName: the list then
// keeps every stack. An empty tagName, a tagValue with no tagName, a tagName
// or a tagValue that the query holds more than one time, and a value that is
// not UTF-8 text or that holds a control, format or separator character give
// errStackTagFilter. It refuses such a value and never changes it.
func stackTagFilter(query url.Values) (stack.TagFilter, bool, error) {
	none := stack.TagFilter{Name: "", Value: "", HasValue: false}

	if err := checkTagFilterValues(query); err != nil {
		return none, false, err
	}

	if !query.Has("tagName") {
		if query.Has("tagValue") {
			return none, false, fmt.Errorf(
				"%w: tagValue needs tagName: run pulumi stack ls --tag name=value", errStackTagFilter,
			)
		}

		return none, false, nil
	}

	name := query.Get("tagName")
	if name == "" {
		return none, false, fmt.Errorf(
			"%w: tagName is empty: run pulumi stack ls --tag name=value", errStackTagFilter,
		)
	}

	return stack.TagFilter{Name: name, Value: query.Get("tagValue"), HasValue: query.Has("tagValue")}, true, nil
}

// checkTagFilterValues returns errStackTagFilter when query holds tagName or
// tagValue more than one time, or a value of them that is not UTF-8 text or
// that holds a control, format or separator character.
func checkTagFilterValues(query url.Values) error {
	for _, key := range []string{"tagName", "tagValue"} {
		values := query[key]
		if len(values) > 1 {
			return fmt.Errorf("%w: send %s at most one time: run pulumi stack ls --tag name=value",
				errStackTagFilter, key)
		}

		for _, v := range values {
			if !utf8.ValidString(v) || ident.HasHidden(v) {
				return fmt.Errorf("%w: %s must be UTF-8 text with no control, format or separator character: "+
					"run pulumi stack ls --tag name=value", errStackTagFilter, key)
			}
		}
	}

	return nil
}

// encodeContinuation returns the token of the page after the stack st.
func encodeContinuation(st stack.Stack, fingerprint string) string {
	token, err := pagetoken.Encode(continuationWire{
		Namespace:   st.Ref.Namespace.String(),
		Project:     st.Ref.Project.String(),
		Stack:       st.Ref.Stack.String(),
		Fingerprint: fingerprint,
	})
	if err != nil {
		return ""
	}

	return token
}

// decodeContinuation returns the cursor of the token. A token that does not
// decode, that another query made, that holds a name that is not valid, or
// whose key lies outside the query gives errContinuationToken. The
// fingerprint is not keyed, so anyone can compute it; the cursor is bound to
// the query by its own names as well.
func decodeContinuation(token string, q stackListQuery) (stack.PageCursor, error) {
	var w continuationWire
	if err := pagetoken.Decode(token, &w); err != nil || !pagetoken.SameFingerprint(w.Fingerprint, q.fingerprint()) {
		return stack.PageCursor{}, errContinuationToken
	}

	// The cursor goes to the store as SQL arguments only. The names must still
	// be valid names, so a tampered token cannot carry other text.
	ref, err := stack.ParseRef(w.Namespace, w.Project, w.Stack)
	if err != nil {
		return stack.PageCursor{}, errContinuationToken
	}

	// Defense in depth: the fingerprint check above and the readable
	// namespaces of the query do not bind the key of the cursor. This check
	// stays so that a token with a valid fingerprint cannot start the page
	// at a key outside the organization or the project of the query.
	if (q.organization != "" && ref.Namespace.String() != q.organization) ||
		(q.project != "" && ref.Project != q.project) {
		return stack.PageCursor{}, errContinuationToken
	}

	return stack.PageCursor{Namespace: ref.Namespace, Project: ref.Project, Name: ref.Stack}, nil
}

// serveStackPage answers one page of the stacks of q that pass the tag filter
// of r (see stackTagFilter), after the stack of the continuationToken of r.
// The answer has a continuationToken while a later page exists, and null on
// the last page.
func (h *Handler) serveStackPage(
	ctx context.Context, w http.ResponseWriter, r *http.Request, p identity.Principal, q stackListQuery,
) {
	tag, filtered, tagErr := stackTagFilter(r.URL.Query())
	if tagErr != nil {
		h.writeError(ctx, w, tagErr)

		return
	}

	if filtered {
		q.tag = &tag
	}

	page := stack.PageQuery{
		After:      nil,
		Project:    q.project,
		Tag:        q.tag,
		Namespaces: q.namespaces,
		Limit:      stackPageSize + 1,
	}

	if raw := r.URL.Query().Get("continuationToken"); raw != "" {
		after, err := decodeContinuation(raw, q)
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		page.After = &after
	}

	stacks, err := h.unlimitedPage(ctx, p, page)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	resp := listStacksResponse{Stacks: nil, ContinuationToken: nil}

	if len(stacks) > stackPageSize {
		stacks = stacks[:stackPageSize]
		next := encodeContinuation(stacks[len(stacks)-1], q.fingerprint())
		resp.ContinuationToken = &next
	}

	resp.Stacks = summarize(stacks)

	h.writeJSON(ctx, w, http.StatusOK, resp)
}

// unlimitedPage returns the stacks of q without each stack whose read an access limit
// refuses p. It reads on until it has q.Limit stacks or the store has no more, so the
// continuation token never names a hidden stack and its absence means the last page.
func (h *Handler) unlimitedPage(
	ctx context.Context, p identity.Principal, q stack.PageQuery,
) ([]stack.Stack, error) {
	if !gate.LimitsExist(ctx, h.authz) {
		return h.stacks.Page(ctx, q)
	}

	out := make([]stack.Stack, 0, q.Limit)

	for {
		rows, err := h.stacks.Page(ctx, q)
		if err != nil {
			return nil, err
		}

		if out, err = h.appendUnlimited(ctx, p, out, rows, q.Limit); err != nil {
			return nil, err
		}

		if len(out) >= q.Limit || len(rows) < q.PageLimit() {
			return out, nil
		}

		last := rows[len(rows)-1].Ref
		q.After = &stack.PageCursor{Namespace: last.Namespace, Project: last.Project, Name: last.Stack}
	}
}

// appendUnlimited appends to out each stack of rows whose read no access limit refuses
// p, until out holds limit stacks.
func (h *Handler) appendUnlimited(
	ctx context.Context, p identity.Principal, out, rows []stack.Stack, limit int,
) ([]stack.Stack, error) {
	for i := range rows {
		if len(out) >= limit {
			return out, nil
		}

		free, err := h.unlimited(ctx, p, &rows[i])
		if err != nil {
			return nil, err
		}

		if free {
			out = append(out, rows[i])
		}
	}

	return out, nil
}

// unlimited reports whether no access limit refuses p the read of st. A limit that the
// server cannot read is an error, never an allow.
func (h *Handler) unlimited(ctx context.Context, p identity.Principal, st *stack.Stack) (bool, error) {
	obj, err := unitObject(st.Ref)
	if err != nil {
		return false, err
	}

	err = gate.ProbeLimits(ctx, h.authz, p, identity.ActionUnitRead, obj.WithUnitID(st.ID.String()))
	if errors.Is(err, identity.ErrDenied) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("access limits of the stack %s: %w", st.Ref, err)
	}

	return true, nil
}
