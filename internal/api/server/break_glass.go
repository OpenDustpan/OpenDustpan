package server

// Break-glass account routes of the installation API. A break-glass account
// is a local person that a site administrator can use when every other
// sign-in path fails, so the routes that change one need a fresh
// authentication and name the object @server:
//
//   - server:read-principals lists the accounts and the live count,
//   - server:manage-principals adds an account with its first passkey and
//     rotates the passkey of an account.
//
// The list route reads the working count of the store at the request time.
// The add and the rotate write their audit entries in the store transaction;
// the passkey service adds the entry of its own change. The store holds one
// transaction for a rotation, so no commit ends the old passkey before the
// new one is stored.
//
// A break-glass account without a passkey is not a working path. The add
// makes one AddBreakGlassPerson call that stores the account and its first
// passkey in one transaction, so a failed add stores nothing. The count
// includes only an account with a passkey and a grant.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Route paths and the description tag of the break-glass accounts.
const (
	breakGlassPath        = "/api/dustpan/v1/break-glass/accounts"
	breakGlassAccountPath = "/api/dustpan/v1/break-glass/accounts/{id}"
	tagBreakGlass         = "break-glass"
)

// maxBreakGlassBodyBytes bounds a break-glass body. A credential ID has at
// most 1023 bytes and a public key at most 4096 bytes, and the JSON carries
// them in base64, so this is ample.
const maxBreakGlassBodyBytes = 16 * 1024

// maxBreakGlassIDLength is the most characters that the ID of a principal
// has. It is the limit that the principal package uses for its own IDs.
const maxBreakGlassIDLength = 64

// errBreakGlassBody reports a body that is not the one of a break-glass
// add or rotation.
var errBreakGlassBody = errors.New(
	`invalid break-glass body: provide {"subject":"...","name":"...","credential":"...","publicKey":"..."} ` +
		`or {"oldPasskey":"pky-...","name":"...","credential":"...","publicKey":"..."}`,
)

// errBreakGlassNotFound is the answer of a rotation of an ID that names no
// break-glass account, and of a passkey that the account does not hold.
var errBreakGlassNotFound = &codedError{
	status: http.StatusNotFound, code: errcode.BreakGlassNotFound, args: nil,
	message: "No break-glass account has this ID, or the passkey is not one of its records. " +
		"List the accounts and their passkeys with GET /api/dustpan/v1/break-glass/accounts.",
}

// errBreakGlassOutsideReach is the answer of a rotation by a caller whose
// reach does not cover the reach of the person.
var errBreakGlassOutsideReach = &codedError{
	status: http.StatusForbidden, code: errcode.LocalUserOutsideReach, args: nil,
	message: "The rotation needs a reach that covers each grant of the person. " +
		"List your grants with GET /api/dustpan/v1/me/grants.",
}

// breakGlassAccountResponse is one break-glass account on the wire. Enabled
// is false after a disable, and a null disabledAt means that the account is
// enabled. The working count of the installation is on the list response,
// not on each account: it also depends on the grants and the passkeys of the
// account.
//
// LastTestAt is the time of the last sign-in of the account, its last test,
// or null when it never signed in. TestDueAt is the time at which the next
// test is due: the last sign-in, or the creation when the account never
// signed in, plus the test period of the list. TestDue is true when the time
// of the answer is at or after TestDueAt.
//
// Contract: never remove or rename these fields.
type breakGlassAccountResponse struct {
	ID          string        `json:"id"`
	Subject     string        `json:"subject"`
	DisplayName string        `json:"displayName"`
	Enabled     bool          `json:"enabled"`
	CreatedAt   string        `json:"createdAt"`
	DisabledAt  *string       `json:"disabledAt"`
	Passkeys    []passkeyBody `json:"passkeys"`
	LastTestAt  *string       `json:"lastTestAt"`
	TestDueAt   string        `json:"testDueAt"`
	TestDue     bool          `json:"testDue"`
}

// breakGlassListResponse is the list of the break-glass accounts with the
// live count. Working is the count of the accounts that the floor rule
// counts at the request time. Missing is the count that the installation
// needs to reach the floor, 0 at or above it. TestPeriod is the effective
// value of the setting principal.breakGlassTestPeriod, as a Go duration.
//
// Contract: never remove or rename these fields.
type breakGlassListResponse struct {
	Accounts   []breakGlassAccountResponse `json:"accounts"`
	Working    int64                       `json:"working"`
	Missing    int64                       `json:"missing"`
	Floor      int                         `json:"floor"`
	TestPeriod string                      `json:"testPeriod"`
}

// addBreakGlassRequest is the body of a break-glass add: the person and the
// first passkey of the account. CredentialID and PublicKey are base64url
// without padding. CreatedAt and the passkey ID come from the server.
type addBreakGlassRequest struct {
	Subject        string   `json:"subject"`
	DisplayName    string   `json:"displayName"`
	Name           string   `json:"name"`
	Credential     string   `json:"credential"`
	PublicKey      string   `json:"publicKey"`
	Transports     []string `json:"transports"`
	SignCount      uint32   `json:"signCount"`
	BackupEligible bool     `json:"backupEligible"`
}

// passkey returns the passkey fields of the body.
func (r addBreakGlassRequest) passkey() breakGlassPasskey {
	return breakGlassPasskey{
		Name: r.Name, CredentialID: r.Credential, PublicKey: r.PublicKey,
		Transports: r.Transports, SignCount: r.SignCount, BackupEligible: r.BackupEligible,
	}
}

// rotateBreakGlassRequest is the body of a break-glass rotation: the passkey
// that ends and the passkey that replaces it.
type rotateBreakGlassRequest struct {
	OldPasskey     string   `json:"oldPasskey"`
	Name           string   `json:"name"`
	Credential     string   `json:"credential"`
	PublicKey      string   `json:"publicKey"`
	Transports     []string `json:"transports"`
	SignCount      uint32   `json:"signCount"`
	BackupEligible bool     `json:"backupEligible"`
}

// passkey returns the passkey fields of the body.
func (r rotateBreakGlassRequest) passkey() breakGlassPasskey {
	return breakGlassPasskey{
		Name: r.Name, CredentialID: r.Credential, PublicKey: r.PublicKey,
		Transports: r.Transports, SignCount: r.SignCount, BackupEligible: r.BackupEligible,
	}
}

// breakGlassPasskey names the fields of a passkey in a break-glass body.
type breakGlassPasskey struct {
	Name           string
	CredentialID   string
	PublicKey      string
	Transports     []string
	SignCount      uint32
	BackupEligible bool
}

// breakGlassRoutes returns the break-glass rows of the route table. A
// handler with no principal service or no passkey service mounts none.
func (h *Handler) breakGlassRoutes() []Route {
	if h.principals == nil || h.passkeys == nil || h.signIn == nil {
		return nil
	}

	read := []identity.Action{identity.ActionServerReadPrincipals}
	manage := []identity.Action{identity.ActionServerManagePrincipals}

	return []Route{
		authorizedRoute(http.MethodGet, breakGlassPath, read, resolveServer, h.listBreakGlass),
		authorizedRoute(http.MethodPost, breakGlassPath, manage, resolveServer,
			h.breakGlassFresh(identity.ActionServerManagePrincipals, h.addBreakGlass)),
		authorizedRoute(http.MethodPost, breakGlassAccountPath+"/rotate", manage, resolveServer,
			h.breakGlassFresh(identity.ActionServerManagePrincipals, h.rotateBreakGlass)),
	}
}

// breakGlassFresh wraps a break-glass write as h.fresh does: the check runs
// for each write, and a refusal writes one failure entry for action on the
// object. The refusal of a console session with an old sign-in also names the
// enrollment path when the person holds no passkey; see breakGlassRefusal.
func (h *Handler) breakGlassFresh(action identity.Action, serve RouteHandler) RouteHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
		ctx := h.withFreshness(r.Context())

		r = r.WithContext(ctx)

		// Defense in depth: the handlers behind this wrapper do not check the
		// session themselves. This check runs for each write, so a new route
		// cannot answer a token by default. The break-glass write is a change
		// of a factor, so the step is always on: use requireAlwaysFresh, not
		// the gated requireFresh, so freshAuthEnabled cannot turn it off.
		if err := h.requireAlwaysFresh(r); err != nil {
			h.appendObjectChange(r, p, obj, serverChange{
				at: h.now(), action: action, object: obj.String(), outcome: audit.OutcomeFailure,
			})
			h.breakGlassRefusal(ctx, w, r, p, err)

			return
		}

		repeatStep(r, stepCheck{ask: h.requireAlwaysFresh, caller: p, action: string(action), object: obj.String()})
		serve(w, r, p, obj)
	}
}

// breakGlassRefusal answers a refused fresh check of a break-glass write. A
// console session whose sign-in is too old, and whose person holds no passkey,
// gets the same code and the same path of a new sign-in as h.fresh gives, and
// a message that also names the path that enrolls a passkey. A person with a
// passkey, an access token and every other refusal get the answer of
// writeError.
func (h *Handler) breakGlassRefusal(
	ctx context.Context, w http.ResponseWriter, r *http.Request, p identity.Principal, err error,
) {
	stale, isStale := errors.AsType[reauthenticateError](err)
	caller, hasSession := sessionFromRequest(r)

	if !isStale || !hasSession {
		h.writeError(ctx, w, err)

		return
	}

	keys, keyErr := h.passkeys.Passkeys(ctx, mfasvc.Actor{
		Entry:       callerEntry(r, p, identity.ActionServerManagePrincipals),
		PrincipalID: caller.Match.Owner.ID,
		SessionID:   "",
		Caller:      nil,
		SignedInAt:  time.Time{},
		Fresh:       false, Generation: 0,
	})
	if keyErr != nil {
		h.writeError(ctx, w, keyErr)

		return
	}

	if len(keys) > 0 {
		h.writeError(ctx, w, err)

		return
	}

	answer := problem.New(http.StatusForbidden, freshStepRequiredCode, fmt.Sprintf(
		"%s. This person has no enrolled passkey, so enroll one first at POST %s.", stale.Error(), passkeyBeginPath,
	))
	answer.Reauthenticate = stale.url

	problemWriter(h.logger).WriteProblem(ctx, w, answer)
}

// listBreakGlass serves GET /api/dustpan/v1/break-glass/accounts: the accounts,
// each with its passkeys, and the live working and missing counts. The count
// is the one of the store at the request time, so a change of a passkey or a
// grant shows in the next list without a write to the account.
func (h *Handler) listBreakGlass(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	accounts, err := h.principals.ListBreakGlassAccounts(ctx)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// The list holds the accounts of the installation only: an account with a
	// namespace is not listed (see ListBreakGlassAccounts). The rotate route
	// reads the same set, and it refuses an account with a namespace (see
	// breakGlassAccount). So the count is the installation count, the same set
	// that the list shows, not the count of one namespace.
	working, err := h.principals.CountWorkingBreakGlass(ctx, h.now())
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	now := h.now()

	// A list that cannot read the test period answers the error: it never
	// shows a default period in place of the stored one.
	period, err := h.principals.BreakGlassTestPeriodNow(ctx)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// A list that cannot read the sign-ins answers the error: it never shows
	// an account as tested, or as not due, without the read.
	tests, err := h.principals.LastBreakGlassTests(ctx, accounts)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	out := breakGlassListResponse{
		Accounts:   make([]breakGlassAccountResponse, 0, len(accounts)),
		Working:    working,
		Missing:    0,
		Floor:      principal.FloorWorkingPaths,
		TestPeriod: period.String(),
	}

	if working < principal.FloorWorkingPaths {
		out.Missing = int64(principal.FloorWorkingPaths) - working
	}

	entry := callerEntry(r, p, identity.ActionServerReadPrincipals)

	for i := range accounts {
		account := &accounts[i]
		keys, keyErr := h.passkeys.Passkeys(ctx, mfasvc.Actor{
			Entry: entry, PrincipalID: account.ID, SessionID: "",
			Caller: nil, SignedInAt: time.Time{}, Fresh: false, Generation: 0,
		})
		if keyErr != nil {
			h.writeError(ctx, w, keyErr)

			return
		}

		item, testErr := breakGlassAccountOf(*account, keys, tests[account.ID], now, period)
		if testErr != nil {
			h.writeError(ctx, w, testErr)

			return
		}

		out.Accounts = append(out.Accounts, item)
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

// addBreakGlass serves POST /api/dustpan/v1/break-glass/accounts: it stores a
// new break-glass person and its first passkey, and answers 201 with the
// account. It accepts the add whatever the current count. A stale fresh
// step answers 403 before this handler runs.
func (h *Handler) addBreakGlass(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	// Defense in depth: the route checks the action too; this check stays so
	// that a caller with no grant never reaches the body read or the service,
	// and it does not rely on the route.
	if h.refuseWithoutAction(ctx, w, r, p, tagBreakGlass) {
		return
	}

	var req addBreakGlassRequest
	if err := readBreakGlassBody(w, r, &req); err != nil {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManagePrincipals, object: tagBreakGlass,
			outcome: audit.OutcomeDenied,
		}, err.Error())
		h.writeError(ctx, w, err)

		return
	}

	// Allowlist check at the boundary. Defense in depth: the principal
	// service validates the subject of the person too; this check stays so
	// that a hostile subject never reaches the service, and it does not rely
	// on it.
	if err := principal.ValidateSubject(req.Subject); err != nil {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManagePrincipals, object: tagBreakGlass,
			outcome: audit.OutcomeDenied,
		}, "the subject is not valid")
		h.writeError(ctx, w, err)

		return
	}

	// Defense in depth: the principal service validates the display name too;
	// this check stays so that a hostile display name never reaches the
	// service, and it does not rely on it.
	if err := checkBreakGlassDisplayName(req.DisplayName); err != nil {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManagePrincipals, object: tagBreakGlass,
			outcome: audit.OutcomeDenied,
		}, "the display name is not valid")
		h.writeError(ctx, w, err)

		return
	}

	key, err := passkeyOf(req.passkey())
	if err != nil {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManagePrincipals, object: tagBreakGlass,
			outcome: audit.OutcomeDenied,
		}, err.Error())
		h.writeError(ctx, w, passkeyError(err))

		return
	}

	// The answer of the add shows the first test of the account. A test
	// period that the server cannot read stops the add before it stores
	// anything.
	period, ok := h.addBreakGlassTestPeriod(w, r, p)
	if !ok {
		return
	}

	entry := callerEntry(r, p, identity.ActionServerManagePrincipals)

	// One call stores the person and its passkey in one transaction, so a
	// failed passkey write leaves no person and needs no compensating delete.
	account, stored, err := h.passkeys.AddBreakGlassPerson(ctx, h.breakGlassActor(r, entry, p), principal.Input{
		Subject: req.Subject, DisplayName: req.DisplayName, Kind: principal.KindPerson,
	}, key)
	if err != nil {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManagePrincipals, object: tagBreakGlass,
			outcome: audit.OutcomeFailure,
		}, refusalReason(err))
		h.writeError(ctx, w, passkeyError(err))

		return
	}

	h.writeNewBreakGlassAccount(ctx, w, account, stored, period)
}

// addBreakGlassTestPeriod reads the test period for an add. On an error it
// writes the failure entry and the error answer, and returns false.
func (h *Handler) addBreakGlassTestPeriod(
	w http.ResponseWriter, r *http.Request, p identity.Principal,
) (time.Duration, bool) {
	period, err := h.principals.BreakGlassTestPeriodNow(r.Context())
	if err != nil {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManagePrincipals, object: tagBreakGlass,
			outcome: audit.OutcomeFailure,
		}, refusalReason(err))
		h.writeError(r.Context(), w, err)

		return 0, false
	}

	return period, true
}

// writeNewBreakGlassAccount answers 201 with the account that an add stored.
// A new account never signed in: its first test is due one test period after
// its creation.
func (h *Handler) writeNewBreakGlassAccount(
	ctx context.Context, w http.ResponseWriter, account principal.Principal, stored mfa.Passkey,
	period time.Duration,
) {
	item, err := breakGlassAccountOf(account, []mfa.Passkey{stored}, time.Time{}, h.now(), period)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusCreated, item)
}

// rotateBreakGlass serves POST /api/dustpan/v1/break-glass/accounts/{id}/rotate:
// it replaces one passkey of the account with a new one in one transaction,
// and answers 204. An ID that names no break-glass account, or a passkey
// that the account does not hold, answers 404 with break-glass.not-found. A
// stale fresh step answers 403 before this handler runs.
func (h *Handler) rotateBreakGlass(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()
	id := r.PathValue("id")

	var req rotateBreakGlassRequest
	if err := readBreakGlassBody(w, r, &req); err != nil {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManagePrincipals, object: tagBreakGlass,
			outcome: audit.OutcomeDenied,
		}, err.Error())
		h.writeError(ctx, w, err)

		return
	}

	// The audit entry names the route object, not the hostile text.
	if reason := rotateIDRefusal(id, req.OldPasskey); reason != "" {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManagePrincipals, object: tagBreakGlass,
			outcome: audit.OutcomeDenied,
		}, reason)
		h.writeError(ctx, w, errBreakGlassNotFound)

		return
	}

	// Defense in depth: the route checks server:manage-principals before this
	// handler runs, and the passkey service checks it again. This check stays
	// so that a new caller of the handler cannot skip the action.
	if h.refuseRotateWithoutAction(ctx, w, r, p, id) {
		return
	}

	account, ok := h.rotateAccount(w, r, p, id)
	if !ok {
		return
	}

	// Defense in depth: the passkey service runs the same reach check and does
	// not rely on this one. This check stays so that a new caller of the route
	// cannot skip the reach check of the account.
	if h.refuseRotateOutsideReach(w, r, p, account, req.OldPasskey) {
		return
	}

	h.rotatePasskeyOf(w, r, p, account.ID, &req)
}

// rotateAccount reads the break-glass account of the ID of the path. It writes
// the denial and the error, and returns false, when the account is not read.
func (h *Handler) rotateAccount(
	w http.ResponseWriter, r *http.Request, p identity.Principal, id string,
) (principal.Principal, bool) {
	ctx := r.Context()

	account, err := h.breakGlassAccount(ctx, id)
	if err != nil {
		reason := "the ID names no break-glass account"
		if !errors.Is(err, errBreakGlassNotFound) {
			reason = "the read of the principal failed"
		}

		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManagePrincipals, object: principal.Ref(id),
			outcome: audit.OutcomeDenied,
		}, reason)
		h.writeError(ctx, w, err)

		var none principal.Principal

		return none, false
	}

	return account, true
}

// rotatePasskeyOf replaces the passkey of the request with the new one in the
// account accountID, and answers 204. It writes the denial and the error when
// the passkey is not valid or the rotation is refused.
func (h *Handler) rotatePasskeyOf(
	w http.ResponseWriter, r *http.Request, p identity.Principal, accountID string, req *rotateBreakGlassRequest,
) {
	ctx := r.Context()

	key, err := passkeyOf(req.passkey())
	if err != nil {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: identity.ActionServerManagePrincipals, object: tagBreakGlass,
			outcome: audit.OutcomeDenied,
		}, err.Error())
		h.writeError(ctx, w, passkeyError(err))

		return
	}

	entry := callerEntry(r, p, identity.ActionServerManagePrincipals)

	err = h.passkeys.RotatePasskey(ctx, h.breakGlassActor(r, entry, p), accountID, req.OldPasskey, key)
	if err != nil {
		switch {
		case errors.Is(err, mfa.ErrNotFound):
			err = errBreakGlassNotFound
		case errors.Is(err, mfa.ErrOutsideReach):
			err = codedWithHint(errBreakGlassOutsideReach, err)
		default:
			err = passkeyError(err)
		}

		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// refuseRotateWithoutAction refuses a rotation by a caller that does not hold
// server:manage-principals on the installation. It writes the denial entry on
// the account ID of the path and the answer, and it returns true when it
// refused. With no authorizer it fails closed.
func (h *Handler) refuseRotateWithoutAction(
	ctx context.Context, w http.ResponseWriter, r *http.Request, p identity.Principal, id string,
) bool {
	return h.refuseWithoutAction(ctx, w, r, p, principal.Ref(id))
}

// refuseWithoutAction refuses a write by a caller that does not hold
// server:manage-principals on the installation. It writes the denial entry on
// object and the answer, and it returns true when it refused. With no
// authorizer it fails closed.
func (h *Handler) refuseWithoutAction(
	ctx context.Context, w http.ResponseWriter, r *http.Request, p identity.Principal, object string,
) bool {
	var err error

	if h.authz == nil {
		err = fmt.Errorf("%w: the server cannot check the action of the caller", identity.ErrDenied)
	} else {
		authErr := h.authz.Authorize(ctx, p, identity.ActionServerManagePrincipals, identity.ServerObject())
		if authErr == nil {
			return false
		}

		err = fmt.Errorf("%w: the caller does not hold %s: %w",
			identity.ErrDenied, identity.ActionServerManagePrincipals, authErr)
	}

	h.appendServerChangeReason(r, p, serverChange{
		at: h.now(), action: identity.ActionServerManagePrincipals, object: object,
		outcome: audit.OutcomeDenied,
	}, refusalReason(err))
	h.writeError(ctx, w, err)

	return true
}

// refuseRotateOutsideReach refuses a rotation by a caller that does not hold
// every action that the grants of the account give: the same check that the
// disable of a principal runs. It writes the denial entry passkey.rotate-refused
// on the old passkey oldPasskey, the same entry that the passkey service writes
// for this refusal, and the answer 403 with local-user.outside-reach. It
// returns true when it refused. With no access service it fails closed.
func (h *Handler) refuseRotateOutsideReach(
	w http.ResponseWriter, r *http.Request, p identity.Principal, account principal.Principal, oldPasskey string,
) bool {
	ctx := r.Context()

	if h.access == nil {
		err := fmt.Errorf("%w: the server cannot check the rights of the caller", identity.ErrDenied)
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: mfasvc.ActionRotateRefused, object: mfasvc.Object(oldPasskey),
			outcome: audit.OutcomeDenied,
		}, refusalReason(err))
		h.writeError(ctx, w, err)

		return true
	}

	if reachErr := h.access.CheckPrincipalGrants(ctx, p, account.ID); reachErr != nil {
		h.appendServerChangeReason(r, p, serverChange{
			at: h.now(), action: mfasvc.ActionRotateRefused, object: mfasvc.Object(oldPasskey),
			outcome: audit.OutcomeDenied,
		}, refusalReason(reachErr))
		h.writeError(ctx, w, errBreakGlassOutsideReach)

		return true
	}

	return false
}

// rotateIDRefusal is the allowlist check at the boundary of the IDs of a
// rotation. It returns the reason of the refusal, or "" when the account ID
// of the path and the old passkey ID of the body are both valid. An ID of
// another shape names no break-glass account or no passkey, so nothing
// reaches a service.
func rotateIDRefusal(id, oldPasskey string) string {
	// Defense in depth: the store reads by placeholder and
	// breakGlassAccount refuses an unknown record; this check stays so that
	// a hostile ID never reaches either layer, and it does not rely on them.
	if !ident.Valid(id, maxBreakGlassIDLength) {
		return "the ID has a form that no break-glass account has"
	}

	// Defense in depth: the passkey service checks the ID with ident.Valid
	// and the store reads it by placeholder; this check stays so that a
	// hostile ID never reaches either layer, and it does not rely on them.
	if !ident.Valid(oldPasskey, mfa.MaxIDLength) {
		return "the old passkey ID has a form that no passkey has"
	}

	return ""
}

// breakGlassActor returns the actor of a break-glass write: the console
// session of the caller, the caller itself, the sign-in time of the
// session, and the audit entry of the request. The fresh check has refused
// a request with no session before the handler runs. A request that reaches
// this function without a session keeps the caller, but it has an empty
// principal ID, an empty session ID and no sign-in time. The passkey service
// refuses an actor with an empty principal ID ("no caller") and writes a
// denial entry. This branch is fail closed and never passes.
func (h *Handler) breakGlassActor(r *http.Request, e audit.Entry, p identity.Principal) *mfasvc.Actor {
	caller, ok := sessionFromRequest(r)
	if !ok {
		return &mfasvc.Actor{
			Entry: e, PrincipalID: "", SessionID: "", Caller: &p, SignedInAt: time.Time{}, Fresh: false, Generation: 0,
		}
	}

	return &mfasvc.Actor{
		Entry:       e,
		PrincipalID: caller.Match.Owner.ID,
		SessionID:   caller.Match.Session.ID,
		Caller:      &p,
		SignedInAt:  caller.Match.Session.AuthTime,
		// The wrapper of the route refused a request with no fresh step. This
		// is a new check for the service, so a route with no wrapper gives
		// false and the service refuses.
		Fresh: h.requireAlwaysFresh(r) == nil, Generation: 0,
	}
}

// breakGlassAccount reads the principal id and refuses one that is not a
// break-glass account of the installation. It answers errBreakGlassNotFound
// for an unknown record, and the store error for a read that failed.
func (h *Handler) breakGlassAccount(ctx context.Context, id string) (principal.Principal, error) {
	account, err := h.principals.GetPrincipal(ctx, id)
	if err != nil {
		if errors.Is(err, principal.ErrNotFound) {
			return principal.Principal{}, errBreakGlassNotFound
		}

		return principal.Principal{}, err
	}

	// Defense in depth: the store counts only a person of the installation
	// with the break-glass flag. This check stays so that a route that names
	// another record never reaches the rotation of the passkey store.
	if !account.BreakGlass || account.Kind != principal.KindPerson || account.Namespace != "" {
		return principal.Principal{}, errBreakGlassNotFound
	}

	return account, nil
}

// readBreakGlassBody reads the JSON body of a break-glass request under the
// limit of the route.
func readBreakGlassBody(w http.ResponseWriter, r *http.Request, dst any) error {
	body, err := readBodyUpTo(w, r, maxBreakGlassBodyBytes, errBreakGlassBody)
	if err != nil {
		return err
	}

	return decodeBody(body, dst, errBreakGlassBody)
}

// maxBreakGlassDisplayNameBytes is the length limit of a display name.
const maxBreakGlassDisplayNameBytes = 255

// breakGlassDisplayNamePunct is the punctuation that a display name can hold
// in addition to letters, marks, digits and single spaces.
const breakGlassDisplayNamePunct = ".,'-_()&@+:#/"

// checkBreakGlassDisplayName refuses a display name that is too long, is not
// UTF-8, starts or ends with white space, holds two spaces in sequence, or
// holds a character outside the allowlist: letters, marks and digits of any
// script, the space U+0020 and breakGlassDisplayNamePunct. An empty display
// name is valid. Each refusal wraps principal.ErrInvalid.
func checkBreakGlassDisplayName(s string) error {
	switch {
	case len(s) > maxBreakGlassDisplayNameBytes:
		return fmt.Errorf("%w: display name longer than %d bytes", principal.ErrInvalid, maxBreakGlassDisplayNameBytes)
	case !utf8.ValidString(s):
		// Defense in depth: JSON decoding yields valid UTF-8, and the
		// allowlist at the end of this function refuses U+FFFD, which a range
		// loop makes of an invalid byte. This check stays so that a caller
		// that holds raw bytes cannot reach the allowlist.
		return fmt.Errorf("%w: display name is not UTF-8", principal.ErrInvalid)
	case strings.TrimSpace(s) != s:
		return fmt.Errorf("%w: display name starts or ends with white space", principal.ErrInvalid)
	case strings.Contains(s, "  "):
		return fmt.Errorf("%w: display name holds two spaces in sequence", principal.ErrInvalid)
	}

	// Defense in depth: the allowlist below refuses each hidden character
	// too; this check stays so that a wider allowlist cannot let one in.
	if err := refuseHidden("display name", s); err != nil {
		return fmt.Errorf("%w: %w", principal.ErrInvalid, err)
	}

	for _, r := range s {
		if !breakGlassDisplayNameRune(r) {
			return fmt.Errorf(
				"%w: display name holds the character %U, which is not a letter, a digit, a space or one of %q",
				principal.ErrInvalid, r, breakGlassDisplayNamePunct,
			)
		}
	}

	return nil
}

// breakGlassDisplayNameRune reports whether r is in the allowlist of a
// display name.
func breakGlassDisplayNameRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || r == ' ' ||
		strings.ContainsRune(breakGlassDisplayNamePunct, r)
}

// passkeyOf returns the passkey of the fields of a break-glass body. The
// service sets its ID, its person and its times. A field outside its limits,
// a transport outside the allowlist, a value that is not base64url without
// padding, or a public key that is not a COSE key of an accepted algorithm
// returns mfa.ErrInvalid.
func passkeyOf(in breakGlassPasskey) (mfa.Passkey, error) {
	if err := mfa.ValidatePasskeyName(in.Name); err != nil {
		return mfa.Passkey{}, err
	}

	credential, err := decodePasskeyValue("credential", in.CredentialID, mfa.MaxCredentialIDBytes)
	if err != nil {
		return mfa.Passkey{}, err
	}

	key, err := decodePasskeyValue("publicKey", in.PublicKey, mfa.MaxPublicKeyBytes)
	if err != nil {
		return mfa.Passkey{}, err
	}

	// Defense in depth: the passkey service and mfa.Passkey.Validate check the
	// key too. This check stays so that a key that the sign-in cannot use never
	// reaches the service, and it does not rely on them.
	if err := mfa.ValidatePublicKey(key); err != nil {
		return mfa.Passkey{}, err
	}

	if err := checkTransports(in.Transports); err != nil {
		return mfa.Passkey{}, err
	}

	return mfa.Passkey{
		CreatedAt: time.Time{}, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "", PersonID: "", Name: in.Name, CredentialID: credential, PublicKey: key,
		Transports: in.Transports, AAGUID: [16]byte{}, SignCount: in.SignCount, BackupEligible: in.BackupEligible,
	}, nil
}

// maxTransportValueRunes caps the transport value that a refusal names. A
// refusal reason is recorded in the audit log, so it must not copy a long
// request value into the log.
const maxTransportValueRunes = 32

// shortTransport returns at most maxTransportValueRunes characters of a
// transport value, for the text of a refusal.
func shortTransport(transport string) string {
	runes := []rune(transport)
	if len(runes) > maxTransportValueRunes {
		runes = runes[:maxTransportValueRunes]
	}

	return string(runes)
}

// checkTransports refuses a transport outside the allowlist or one that the
// body names twice.
func checkTransports(transports []string) error {
	for i, transport := range transports {
		if !mfa.ValidTransport(transport) {
			return fmt.Errorf("%w: transport %q is not on the allowlist", mfa.ErrInvalid, shortTransport(transport))
		}

		if slices.Contains(transports[:i], transport) {
			return fmt.Errorf("%w: transport %q is named twice", mfa.ErrInvalid, shortTransport(transport))
		}
	}

	return nil
}

// decodePasskeyValue decodes one base64url value of a break-glass body and
// checks its length.
func decodePasskeyValue(field, value string, maxLen int) ([]byte, error) {
	b, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not base64url without padding", mfa.ErrInvalid, field)
	}

	if len(b) == 0 || len(b) > maxLen {
		return nil, fmt.Errorf("%w: %s has %d bytes, want 1 to %d", mfa.ErrInvalid, field, len(b), maxLen)
	}

	return b, nil
}

// breakGlassAccountOf returns the wire form of account with its passkeys and
// the state of its regular test at now under period. last is the time of its
// last test, or zero when it never signed in. It returns ErrInvalid for a
// period outside the bounds of the setting.
func breakGlassAccountOf(
	account principal.Principal, keys []mfa.Passkey, last, now time.Time, period time.Duration,
) (breakGlassAccountResponse, error) {
	dueAt, due, err := principal.BreakGlassTestDue(account.CreatedAt, last, now, period)
	if err != nil {
		return breakGlassAccountResponse{}, fmt.Errorf("the test state of break-glass account %s: %w", account.ID, err)
	}

	out := breakGlassAccountResponse{
		ID: account.ID, Subject: account.Subject, DisplayName: account.DisplayName,
		Enabled:   account.DisabledAt.IsZero(),
		CreatedAt: wireTime(account.CreatedAt), DisabledAt: nil,
		Passkeys:   make([]passkeyBody, 0, len(keys)),
		LastTestAt: nil, TestDueAt: wireTime(dueAt), TestDue: due,
	}

	if !last.IsZero() {
		at := wireTime(last)
		out.LastTestAt = &at
	}

	if !account.DisabledAt.IsZero() {
		at := wireTime(account.DisabledAt)
		out.DisabledAt = &at
	}

	for i := range keys {
		out.Passkeys = append(out.Passkeys, passkeyBodyOf(keys[i]))
	}

	return out, nil
}
