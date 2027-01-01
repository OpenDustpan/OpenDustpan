package server

// Namespace routes of the installation API: create a namespace, and list
// the namespaces the caller may read.
//
// POST /api/server/namespaces creates a namespace whose primary installation is the installation
// of the server. The bootstrap admin token calls it on an empty installation
// for the first namespace. It needs the action server:create-namespace on
// the installation. A creator with a stored principal holds the
// namespace-admin role on the new namespace: the grant and the namespace
// commit in one transaction, and the grant writes an audit entry.
//
// GET /api/server/namespaces lists the namespaces where the caller holds
// namespace:read, in the order of the name column of the store, one page at
// a time. The caller needs only caller:read. A grant on the namespace or on
// the installation puts the namespace in the list; a namespace that the
// caller reaches only through a collection or a unit grant is not listed.
// Paging is by name with an opaque, sealed cursor: limit names the page size,
// and cursor is the nextCursor of the page before. A cursor works only with
// the filter that made it, so a cursor of another query answers 400. With the
// cursor the order is stable. The total is on the first page only, and null
// on the pages after it. The list writes no audit entry. With no access
// service only administrators list (all namespaces) and everybody else gets
// an empty page.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/pagetoken"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// errInvalidNamespaceBody reports a namespace create body that is not valid JSON
// with a name. classify maps it to 400.
var errInvalidNamespaceBody = errors.New(`invalid namespace body: provide {"name":"..."}`)

// maxNamespaceBodyBytes bounds a namespace create body the resolver reads
// before the handler. A name holds at most 100 characters, so this is ample.
const maxNamespaceBodyBytes = 8192

// createNamespaceRequest is the create body: the name of the namespace and
// the optional opt-out of the default placement. When defaultPlacement is
// missing, it is true: the namespace gets the collection default and one
// catch-all placement rule for each tool.
type createNamespaceRequest struct {
	Name             string `json:"name"`
	DefaultPlacement *bool  `json:"defaultPlacement,omitempty"`
}

// createNamespaceResponse answers a created namespace: its stable ID, name,
// primary installation, failover version and creation time. Times are UTC in RFC 3339 with
// nanoseconds, the wire form of backup times.
//
// Contract: never remove or rename these fields. The command and the console
// read only this API, and they update on their own schedule.
type createNamespaceResponse struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	PrimaryInstallation string `json:"primaryInstallation"`
	FailoverVersion     int64  `json:"failoverVersion"`
	CreatedAt           string `json:"createdAt"`
}

// decodeNamespaceName reads body as a create request and answers the parsed
// namespace name.
func decodeNamespaceName(body []byte) (namespace.Name, error) {
	name, _, err := decodeNamespaceCreate(body)

	return name, err
}

// decodeNamespaceCreate reads body as a create request and answers the parsed
// namespace name and whether the namespace keeps the default placement. A
// missing defaultPlacement keeps it.
func decodeNamespaceCreate(body []byte) (namespace.Name, bool, error) {
	var req createNamespaceRequest

	if err := json.Unmarshal(body, &req); err != nil {
		return "", false, errInvalidNamespaceBody
	}

	name, err := namespace.ParseNewName(req.Name)
	if err != nil {
		return "", false, err
	}

	return name, req.DefaultPlacement == nil || *req.DefaultPlacement, nil
}

// resolveCreateNamespace returns the object the create acts on: the
// installation. It reads the body with http.MaxBytesReader and restores
// r.Body before returning, so the handler can read it again. A missing or
// bad name fails before authorization runs.
func resolveCreateNamespace(w http.ResponseWriter, r *http.Request) (identity.Object, error) {
	body, err := readBodyUpTo(w, r, maxNamespaceBodyBytes, errInvalidNamespaceBody)
	if err != nil {
		return identity.Object{}, err
	}

	r.Body = io.NopCloser(bytes.NewReader(body))

	if _, err := decodeNamespaceName(body); err != nil {
		return identity.Object{}, err
	}

	return identity.ServerObject(), nil
}

// createNamespace serves POST /api/server/namespaces: it creates a namespace
// with the installation of the server as primary installation and answers 201 with it. A duplicate
// answers 409. A bad name answers 400.
func (h *Handler) createNamespace(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	body, err := readBodyUpTo(w, r, maxNamespaceBodyBytes, errInvalidNamespaceBody)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	name, defaultPlacement, err := decodeNamespaceCreate(body)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	ns, err := h.storeNamespace(r, p, name, defaultPlacement)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusCreated, createNamespaceResponse{
		ID:                  ns.ID.String(),
		Name:                ns.Name.String(),
		PrimaryInstallation: ns.PrimaryInstallation.String(),
		FailoverVersion:     ns.FailoverVersion,
		CreatedAt:           ns.CreatedAt.UTC().Format(time.RFC3339Nano),
	})
}

// storeNamespace checks the name before it takes the lock.
func (h *Handler) storeNamespace(
	r *http.Request, p identity.Principal, name namespace.Name, defaultPlacement bool,
) (namespace.Namespace, error) {
	if _, err := namespace.ParseNewName(name.String()); err != nil {
		return namespace.Namespace{}, err
	}

	return h.storeNewNamespace(r, p, name, defaultPlacement)
}

// storeNewNamespace stores the namespace name. With an access service, the
// namespace, the namespace-admin grant of the creator, the default placement
// (unless the request opts out) and the audit entries commit together. It
// does not wrap the error: the error of either service already starts with
// "create namespace" and the name, and the 400 and 409 answers send its text.
func (h *Handler) storeNewNamespace(
	r *http.Request,
	p identity.Principal,
	name namespace.Name,
	defaultPlacement bool,
) (namespace.Namespace, error) {
	ctx := r.Context()
	rec, locked, err := h.namespaceLock(ctx, name)
	if !locked && h.access == nil {
		return h.namespaces.Create(ctx, name)
	}
	opts := access.CreateOptions{DefaultPlacement: defaultPlacement}
	var ns namespace.Namespace
	if err == nil {
		ns, err = h.namespaces.CreateWith(ctx, name, func(ctx context.Context, ns namespace.Namespace) error {
			var writeErr error
			switch {
			case h.access != nil:
				e := callerEntry(r, p, identity.ActionServerCreateNamespace)
				if locked {
					_, writeErr = h.access.CreateNamespaceRecording(
						ctx,
						e,
						p,
						ns,
						access.RecordingOptions{Options: opts, Record: rec},
					)
				} else {
					_, writeErr = h.access.CreateNamespace(ctx, e, p, ns, opts)
				}
			case h.namespaceRecorder == nil:
				// Defense in depth: a handler built without the production store must not skip the record.
				writeErr = access.ErrRecordingUnsupported
			default:
				writeErr = h.namespaceRecorder.CreateNamespaceRecording(ctx, ns, rec)
			}
			return writeErr
		})
	}
	if err != nil {
		if locked && !errors.Is(err, namespace.ErrAlreadyExists) && !access.IsHousekeepingRefusal(err) {
			h.guard.Record(
				ctx,
				r,
				p,
				denials.Denial{
					Action:       identity.ActionServerCreateNamespace,
					Object:       identity.ServerObject(),
					Reason:       "cannot record the IP allowlist lock",
					ReasonWithin: nil,
					Window:       0,
				},
			)
		}
		return namespace.Namespace{}, err
	}
	return ns, nil
}

// namespaceLock checks the installation switch independently when the
// recorder is missing. A handler with no settings has no static lock.
func (h *Handler) namespaceLock(ctx context.Context, name namespace.Name) (audit.Conditional, bool, error) {
	var none audit.Conditional
	if h.lockRecorder != nil {
		rec, locked := h.lockRecorder.LockEntry(name)
		return rec, locked, nil
	}
	if h.settings == nil {
		return none, false, nil
	}
	if _, ok := h.settings.Registry().Lookup(setting.LevelInstallation, ipallow.SettingEnabled); !ok {
		return none, false, nil
	}
	item, err := h.settings.Effective(ctx, setting.InstallationScope(), ipallow.SettingEnabled)
	if err != nil {
		return none, true, fmt.Errorf("read the IP allowlist lock: %w", err)
	}
	if item.Locked {
		return none, true, access.ErrRecordingUnsupported
	}
	return none, false, nil
}

// errNamespaceCursor reports a cursor that does not decode to a namespace
// name. classify maps it to 400.
var errNamespaceCursor = errors.New("invalid cursor: provide the nextCursor of the page before")

// errNoCursorSealer reports a handler without a cursor sealer. The list fails
// closed with this error, so it never answers an unsealed cursor.
var errNoCursorSealer = errors.New("namespace cursor sealer is not configured")

// namespaceCursorWire is the opaque cursor of the namespace list: the sealed
// fingerprint of the filter and name of the last namespace of the page before. The
// fingerprint must stay in the seal: it is a digest with no key over the left-out
// names, so a caller who reads it can test a guess of a hidden name.
type namespaceCursorWire struct {
	After string `json:"a"`
}

// listNamespacesResponse is one page of GET /api/server/namespaces.
// Namespaces holds the page in the order of the name column of the store,
// never null. NextCursor is empty on the last page. Total is the count of
// every visible namespace, on the first page only, and null on the pages
// after it.
//
// Contract: never remove or rename these fields. The console reads only
// this API, and it updates on its own schedule.
type listNamespacesResponse struct {
	Namespaces []createNamespaceResponse `json:"namespaces"`
	NextCursor string                    `json:"nextCursor"`
	Total      *int64                    `json:"total"`
}

// namespaceListQuery is one validated list request: the page size, the
// sealed cursor of the page before, the name after which the page starts, and
// whether it is the first page.
type namespaceListQuery struct {
	limit  int
	cursor string
	after  namespace.Name
	first  bool
}

// listNamespaces serves GET /api/server/namespaces: one page of the
// namespaces where the caller holds namespace:read, in the order of the
// name column of the store. With the cursor the order is stable. A bad limit
// or cursor answers 400. A store without the paging port answers 501.
func (h *Handler) listNamespaces(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	filter, empty, err := h.visibleNamespaces(ctx, p)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	fingerprint := namespaceListFingerprint(filter)

	query, err := parseNamespaceList(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if query.cursor != "" {
		if query.after, err = h.openNamespaceCursor(ctx, fingerprint, query.cursor); err != nil {
			h.writeError(ctx, w, err)

			return
		}
	}

	if empty {
		var total *int64

		if query.first {
			var zero int64

			total = &zero
		}

		h.writeJSON(ctx, w, http.StatusOK, emptyNamespacePage(total))

		return
	}

	out, err := h.readNamespacePage(ctx, query, filter, fingerprint)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

// namespaceListFingerprint returns a short digest of the filter of a
// namespace list, so a cursor works only with the query that made it. The
// page size is not part of it: a caller may change the limit between pages.
// The key of the filter gives each kind of filter its own prefix and holds
// the left-out names, so a filter of the one namespace "all" never gives the
// fingerprint of the filter of all namespaces, and a cursor made before a
// namespace was left out does not page the new filter.
func namespaceListFingerprint(filter namespace.Filter) string {
	return pagetoken.Fingerprint(filter.Key())
}

// parseNamespaceList reads the limit and the cursor of a list request: the
// page size and the sealed cursor of the page before.
func parseNamespaceList(r *http.Request) (namespaceListQuery, error) {
	var none namespaceListQuery

	req, err := pageRequest(r)
	if err != nil {
		return none, err
	}

	limit := req.Limit
	if limit == 0 {
		limit = access.DefaultLimit
	}

	if limit < 1 || limit > access.MaxLimit {
		return none, errPageQuery
	}

	cursor, first, err := parseNamespaceCursor(req.Cursor)
	if err != nil {
		return none, err
	}

	return namespaceListQuery{limit: limit, cursor: cursor, after: "", first: first}, nil
}

// parseNamespaceCursor reads a cursor of listNamespaces: empty means the
// first page, otherwise the sealed cursor of the last namespace of the page
// before. It answers whether the request asks for the first page.
func parseNamespaceCursor(raw string) (string, bool, error) {
	if raw == "" {
		return "", true, nil
	}

	var wire namespaceCursorWire
	if err := pagetoken.Decode(raw, &wire); err != nil || wire.After == "" {
		return "", false, errNamespaceCursor
	}

	return wire.After, false, nil
}

// readNamespacePage reads one page of the namespaces of filter: at most the
// page size rows after the cursor, with the total on the first page only.
func (h *Handler) readNamespacePage(
	ctx context.Context, query namespaceListQuery, filter namespace.Filter, fingerprint string,
) (listNamespacesResponse, error) {
	page, err := h.namespaces.PageNamespaces(ctx, namespace.PageQuery{
		After: query.after, Limit: query.limit + 1, Filter: filter,
	})
	if err != nil {
		return listNamespacesResponse{}, err
	}

	nextCursor := ""

	if len(page) > query.limit {
		page = page[:query.limit]

		var cursor string
		if cursor, err = h.sealNamespaceCursor(ctx, fingerprint, page[len(page)-1].Name); err != nil {
			return listNamespacesResponse{}, err
		}

		token, err := pagetoken.Encode(namespaceCursorWire{After: cursor})
		if err != nil {
			return listNamespacesResponse{}, fmt.Errorf("encode namespace cursor: %w", err)
		}

		nextCursor = token
	}

	var total *int64

	if query.first {
		n, err := h.namespaces.CountNamespaces(ctx, filter)
		if err != nil {
			return listNamespacesResponse{}, err
		}

		total = &n
	}

	out := listNamespacesResponse{
		Namespaces: make([]createNamespaceResponse, 0, len(page)), NextCursor: nextCursor, Total: total,
	}
	for i := range page {
		out.Namespaces = append(out.Namespaces, createNamespaceResponse{
			ID:                  page[i].ID.String(),
			Name:                page[i].Name.String(),
			PrimaryInstallation: page[i].PrimaryInstallation.String(),
			FailoverVersion:     page[i].FailoverVersion,
			CreatedAt:           page[i].CreatedAt.UTC().Format(time.RFC3339Nano),
		})
	}

	return out, nil
}

// namespaceCursorAAD binds a sealed cursor to the filter of the list, so a
// cursor works only in the token of the query that made it.
func namespaceCursorAAD(fingerprint string) []byte {
	return []byte("namespace-list-cursor\n" + fingerprint)
}

// sealNamespaceCursor returns the cursor of a page token for the namespace
// after. A handler without a sealer fails closed: it answers an error and
// never an unsealed cursor.
func (h *Handler) sealNamespaceCursor(
	ctx context.Context, fingerprint string, after namespace.Name,
) (string, error) {
	if h.cursors == nil {
		return "", errNoCursorSealer
	}

	sealed, err := h.cursors.Wrap(ctx, []byte(fingerprint+"\n"+after.String()), namespaceCursorAAD(fingerprint))
	if err != nil {
		return "", fmt.Errorf("seal namespace cursor: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

// openNamespaceCursor returns the namespace name that a cursor holds. A
// handler without a sealer, a cursor that does not open, and a cursor that
// does not hold a namespace name give errNamespaceCursor.
func (h *Handler) openNamespaceCursor(
	ctx context.Context, fingerprint, cursor string,
) (namespace.Name, error) {
	if h.cursors == nil || cursor == "" || len(cursor) > pagetoken.MaxLen {
		return "", errNamespaceCursor
	}

	// Strict decoding still ignores CR and LF. The seal authenticates the
	// bytes, so also require the exact text that sealNamespaceCursor emits.
	sealed, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || base64.RawURLEncoding.EncodeToString(sealed) != cursor {
		return "", errNamespaceCursor
	}

	plain, err := h.cursors.Unwrap(ctx, sealed, namespaceCursorAAD(fingerprint))
	if err != nil {
		return "", errNamespaceCursor
	}

	// Defense in depth: the AAD of the seal refuses a cursor of another query
	// too, and this check stays so that a change to the seal cannot skip it.
	sealedFor, after, found := strings.Cut(string(plain), "\n")
	if !found || !pagetoken.SameFingerprint(sealedFor, fingerprint) {
		return "", errNamespaceCursor
	}

	name, err := namespace.ParseName(after)
	if err != nil {
		return "", errNamespaceCursor
	}

	return name, nil
}

// visibleNamespaces answers the filter of the namespaces where p holds
// namespace:read, as the authorizer of the routes lists them, so the IP
// allowlist of each namespace applies. A caller whose scope holds every
// namespace, such as an administrator, gets every namespace except the
// namespaces that the scope leaves out, for example a namespace whose IP
// allowlist refuses the client address. Empty is true when no namespace can
// qualify, so the caller answers the empty page without calling the store.
// With no access service only an administrator lists, through the same
// authorizer. The filter runs in the SQL query, never after paging.
func (h *Handler) visibleNamespaces(
	ctx context.Context, p identity.Principal,
) (namespace.Filter, bool, error) {
	none := namespace.NamedNamespaces()

	if h.access == nil && !p.Admin {
		return none, true, nil
	}

	scope, err := h.authz.ListObjects(ctx, p, identity.ActionNamespaceRead)
	if err != nil {
		return none, false, err
	}

	if leftOut, every := scope.EveryObjectExcept(); every {
		return namespace.EveryNamespace(leftOut...), false, nil
	}

	names := make([]namespace.Name, 0, len(scope.Namespaces))
	for i := range scope.Namespaces {
		names = append(names, scope.Namespaces[i].Namespace())
	}

	slices.Sort(names)
	names = slices.Compact(names)

	if len(names) == 0 {
		return none, true, nil
	}

	return namespace.NamedNamespaces(names...), false, nil
}

// emptyNamespacePage answers the page of a caller that sees no namespace:
// no rows and no next page. Total is 0 on the first page and null after it,
// so the caller passes what the request asked for.
func emptyNamespacePage(total *int64) listNamespacesResponse {
	return listNamespacesResponse{Namespaces: []createNamespaceResponse{}, NextCursor: "", Total: total}
}
