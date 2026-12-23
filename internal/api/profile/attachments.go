package profile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/pagetoken"
	"opendustpan.org/opendustpan/internal/profileattachsvc"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

const (
	// maxAttachBodyBytes bounds the body of an attach.
	maxAttachBodyBytes = 4 << 10
	// defaultAttachmentPage is the page size of a list with no pageSize.
	defaultAttachmentPage = 50
)

// attachmentObject names the object that holds an attachment.
type attachmentObject struct {
	// Kind is namespace, collection or unit.
	Kind string `json:"kind"`
	// ID is the stable ID. A namespace has none.
	ID string `json:"id,omitempty"`
}

// attachBody is the body of an attach.
type attachBody struct {
	Profile  string           `json:"profile"`
	Object   attachmentObject `json:"object"`
	Tag      string           `json:"tag,omitempty"`
	Position int              `json:"position"`
	Reason   string           `json:"reason,omitempty"`
}

// attachmentObjectEntry is the object of an attachment as the API answers it.
// Name is the reference of the object now.
type attachmentObjectEntry struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
}

// attachmentEntry is one attachment as the API answers it.
type attachmentEntry struct {
	ID        string                `json:"id"`
	Profile   string                `json:"profile"`
	Object    attachmentObjectEntry `json:"object"`
	Tag       string                `json:"tag"`
	Position  int                   `json:"position"`
	Authority string                `json:"authority"`
	CreatedBy string                `json:"createdBy"`
	CreatedAt string                `json:"createdAt"`
	ETag      string                `json:"etag"`
}

type listAttachmentsResponse struct {
	Attachments   []attachmentEntry `json:"attachments"`
	NextPageToken string            `json:"nextPageToken,omitempty"`
}

func attachmentETag(a profile.Attachment) string {
	return `"` + string(a.ID()) + "." + strconv.Itoa(a.Version()) + `"`
}

func toAttachment(a profile.Attachment) attachmentEntry {
	kind, id := a.ObjectKey()

	return attachmentEntry{
		ID: string(a.ID()), Profile: string(a.Profile()),
		Object: attachmentObjectEntry{Kind: string(kind), ID: id, Name: a.Object().String()},
		Tag:    string(a.Tag()), Position: a.Position(), Authority: a.Authority(),
		CreatedBy: a.CreatedBy(), CreatedAt: formatTime(a.CreatedAt()), ETag: attachmentETag(a),
	}
}

// attachmentAnswer answers a write of an attachment with the attachment.
func attachmentAnswer(status int) answerFunc {
	return func(result any) (idempotency.Answer, error) {
		a, ok := result.(profile.Attachment)
		if !ok {
			return idempotency.Answer{}, errWrittenResult
		}

		return jsonAnswer(status, attachmentETag(a), toAttachment(a))
	}
}

// guarded returns the check of one action for p that writes a refusal to the
// audit log, as the wrapper does for the other routes.
func (h *Handler) guarded(r *http.Request, p identity.Principal) profileattachsvc.Check {
	return func(_ context.Context, action identity.Action, obj identity.Object) error {
		return h.kit().AuthorizeAll(r, p, obj, []identity.Action{action})
	}
}

// attachRequest reads the body of an attach. It puts the bytes back, so the
// handler and the digest of the idempotency key read the same body.
func attachRequest(r *http.Request, ns namespace.Name) (profileattachsvc.Request, error) {
	var none profileattachsvc.Request

	raw, err := io.ReadAll(io.LimitReader(r.Body, maxAttachBodyBytes+1))
	if err != nil || len(raw) > maxAttachBodyBytes {
		return none, problem.BadRequest(errcode.RequestBodyInvalid,
			fmt.Sprintf("the request body is not readable or is over %d bytes", maxAttachBodyBytes))
	}

	var body attachBody

	r.Body = io.NopCloser(bytes.NewReader(raw))
	if decodeErr := route.DecodeBody(nil, r, maxAttachBodyBytes, &body); decodeErr != nil {
		return none, decodeErr
	}

	r.Body = io.NopCloser(bytes.NewReader(raw))

	ref, err := profile.ParseRef(body.Profile)
	if err != nil {
		return none, fmt.Errorf("profile: %w", err)
	}

	tag := profile.TagLatest
	if body.Tag != "" {
		if tag, err = profile.ParseTagName(body.Tag); err != nil {
			return none, fmt.Errorf("tag: %w", err)
		}
	}

	return profileattachsvc.Request{
		Namespace: ns, Profile: ref, Kind: profile.AttachmentKind(body.Object.Kind), ObjectID: body.Object.ID,
		Tag: tag, Position: body.Position, Reason: body.Reason,
	}, nil
}

// onNamespaceFirst answers err, the refusal of a malformed request, after the
// checks of actions on the namespace: a caller with no access gets the refusal of
// the namespace for each such request.
func (h *Handler) onNamespaceFirst(
	r *http.Request, p identity.Principal, obj identity.Object, err error, actions ...identity.Action,
) error {
	if denied := h.kit().AuthorizeAll(r, p, obj, actions); denied != nil {
		return denied
	}

	return err
}

// checkAttach checks each action of an attach.
func (h *Handler) checkAttach(r *http.Request, p identity.Principal, obj identity.Object) error {
	in, err := attachRequest(r, obj.Namespace())
	if err != nil {
		return h.onNamespaceFirst(r, p, obj, err,
			identity.ActionProfileAttach, identity.ActionProfileOpen, identity.ActionUnitManage)
	}

	return h.attachments.CheckAttach(r.Context(), h.guarded(r, p), in)
}

func attachmentOf(r *http.Request) (profile.AttachmentID, error) {
	id, err := profile.ParseAttachmentID(r.PathValue("attachment"))
	if err != nil {
		return "", fmt.Errorf("attachment: %w", err)
	}

	return id, nil
}

func (h *Handler) checkReadAttachment(r *http.Request, p identity.Principal, obj identity.Object) error {
	id, err := attachmentOf(r)
	if err != nil {
		return h.onNamespaceFirst(r, p, obj, err, identity.ActionProfileRead)
	}

	return h.attachments.CheckRead(r.Context(), h.guarded(r, p), obj.Namespace(), id)
}

// unlessGone passes a request on an attachment that does not exist. The check
// asked for each action on the namespace first. So the replay of a detach
// answers the stored answer, and the handler answers 404 to a new request.
func unlessGone(err error) error {
	if errors.Is(err, profileattachsvc.ErrGone) {
		return nil
	}

	return err
}

func (h *Handler) checkDetach(r *http.Request, p identity.Principal, obj identity.Object) error {
	id, err := attachmentOf(r)
	if err != nil {
		return h.onNamespaceFirst(r, p, obj, err, identity.ActionProfileAttach, identity.ActionUnitManage)
	}

	return unlessGone(h.attachments.CheckDetach(r.Context(), h.guarded(r, p), obj.Namespace(), id))
}

func (h *Handler) checkReauthorize(r *http.Request, p identity.Principal, obj identity.Object) error {
	id, err := attachmentOf(r)
	if err != nil {
		return h.onNamespaceFirst(r, p, obj, err,
			identity.ActionProfileAttach, identity.ActionProfileOpen, identity.ActionUnitManage)
	}

	return unlessGone(h.attachments.CheckReauthorize(r.Context(), h.guarded(r, p), obj.Namespace(), id))
}

// attach serves POST /profile-attachments.
func (h *Handler) attach(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	in, err := attachRequest(r, obj.Namespace())
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	got, err := h.attachments.Attach(ctx, actorOf(r, p), in)
	h.sendAttachment(ctx, w, http.StatusCreated, got, err)
}

// reauthorize serves POST /profile-attachments/{attachment}/reauthorize.
func (h *Handler) reauthorize(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	at, err := attachmentAnchor(r, obj.Namespace())
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	got, err := h.attachments.Reauthorize(ctx, actorOf(r, p), at, queryOf(r).Get("reason"))
	h.sendAttachment(ctx, w, http.StatusOK, got, stale(err))
}

// detach serves DELETE /profile-attachments/{attachment}.
func (h *Handler) detach(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	at, err := attachmentAnchor(r, obj.Namespace())
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if err = h.attachments.Detach(ctx, actorOf(r, p), at, queryOf(r).Get("reason")); err != nil {
		h.writeError(ctx, w, stale(err))

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// getAttachment serves GET /profile-attachments/{attachment}.
func (h *Handler) getAttachment(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	id, err := attachmentOf(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	got, err := h.attachments.Get(ctx, actorOf(r, p), obj.Namespace(), id)
	h.sendAttachment(ctx, w, http.StatusOK, got, err)
}

// sendAttachment answers got, or err when it is not nil.
func (h *Handler) sendAttachment(
	ctx context.Context, w http.ResponseWriter, status int, got profile.Attachment, err error,
) {
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	a, err := attachmentAnswer(status)(got)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	idempotent.Write(w, a)
}

// attachmentAnchor reads the attachment of the path and its version from
// If-Match. A missing header answers 428. A tag of another attachment and a
// weak tag answer 412.
func attachmentAnchor(r *http.Request, ns namespace.Name) (profile.AttachmentAnchor, error) {
	var none profile.AttachmentAnchor

	id, err := attachmentOf(r)
	if err != nil {
		return none, err
	}

	raw := strings.TrimSpace(apidesc.Header(r, "If-Match"))
	if raw == "" {
		return none, errPreconditionRequired
	}

	prefix := `"` + string(id) + "."

	num, found := strings.CutPrefix(raw, prefix)
	num, closed := strings.CutSuffix(num, `"`)
	version, convErr := strconv.Atoi(num)

	if !found || !closed || convErr != nil || version < 1 {
		return none, errAttachmentPrecondition
	}

	return profile.AttachmentAnchor{Namespace: ns, ID: id, Version: version}, nil
}

var errAttachmentPrecondition = problem.Fixed(
	http.StatusPreconditionFailed,
	errcode.RequestPreconditionFailed,
	"If-Match does not match the attachment: read it again and send the new ETag",
)

// listAttachments serves GET /profile-attachments.
func (h *Handler) listAttachments(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	f, digest, err := attachmentFilter(r, obj.Namespace())
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	page, err := h.attachments.List(ctx, actorOf(r, p), f)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	resp := listAttachmentsResponse{Attachments: make([]attachmentEntry, 0, len(page)), NextPageToken: ""}
	for i := range page {
		resp.Attachments = append(resp.Attachments, toAttachment(page[i]))
	}

	// A full page can be the last one. Then the next page is empty.
	if len(page) == f.Limit {
		token, encodeErr := pagetoken.Encode(pageToken{After: string(page[len(page)-1].ID()), Fingerprint: digest})
		if encodeErr != nil {
			h.writeError(ctx, w, encodeErr)

			return
		}

		resp.NextPageToken = token
	}

	h.writeJSON(ctx, w, http.StatusOK, resp)
}

// attachmentFilter reads the query of a list, and the fingerprint of its page
// token.
func attachmentFilter(r *http.Request, ns namespace.Name) (profileattachsvc.Filter, string, error) {
	q := queryOf(r)
	f := profileattachsvc.Filter{
		Namespace: ns, Profile: nil, Unit: q.Get("unit"), After: "", Limit: defaultAttachmentPage,
	}

	if raw := q.Get("pageSize"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > profile.MaxAttachmentPage {
			return f, "", problem.BadRequest(errcode.RequestInvalidQuery,
				fmt.Sprintf("pageSize must be a number from 1 to %d", profile.MaxAttachmentPage))
		}

		f.Limit = n
	}

	if raw := q.Get("profile"); raw != "" {
		ref, err := profile.ParseRef(raw)
		if err != nil {
			return f, "", fmt.Errorf("profile: %w", err)
		}

		f.Profile = &ref
	}

	digest := fingerprint(ns, "attachments\x00"+q.Get("profile")+"\x00"+f.Unit)

	after, err := decodeToken(q.Get("pageToken"), digest)
	if err != nil || after == "" {
		return f, digest, err
	}

	f.After, err = profile.ParseAttachmentID(string(after))

	return f, digest, err
}
