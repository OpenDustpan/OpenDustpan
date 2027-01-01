package server

// Principal and group routes of the installation API (ADR 52, decisions 1,
// 2 and 4). Principals and groups belong to the installation, so every route
// acts on the object @server:
//
//   - server:read-principals reads principals, groups and members,
//   - server:manage-principals creates, changes and deletes principals,
//   - server:manage-groups creates, changes and deletes groups and their
//     memberships.
//
// Each change writes its audit entry in the transaction of the change (fail
// closed): when the entry cannot be written, the change fails with 500 and
// the store does not change. A refused change writes a failure entry after
// the fact: a lost failure entry is logged and counted. A group write that
// leaves too few working break-glass accounts writes its denied entry in the
// transaction of the write, so a failed entry fails the write. A disable or
// delete that does so writes one denied entry before the answer instead.
//
// The list routes answer one page: the query parameters limit (1 to 1000;
// 100 when the request names none, and 0 answers 400), cursor (the
// nextCursor of the page before, at most 512 bytes) and prefix (the start of
// the subject, or of the group name without regard to case). The list of
// principals also takes kind (person, service, workload or agent).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/breakglass"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// maxPrincipalBodyBytes bounds a principal or group body. The fields hold at
// most a few kilobytes of text, so this is ample.
const maxPrincipalBodyBytes = 16 * 1024

// Body errors of the principal and group routes. classify maps each to 400.
var (
	errPrincipalBody = errors.New(
		`invalid principal body: provide {"subject":"...","displayName":"...","kind":"person|service|workload"}`,
	)
	errPrincipalChangeBody = errors.New(`invalid principal change body: provide {"displayName":"..."}`)
	errGroupBody           = errors.New(`invalid group body: provide {"name":"...","description":"..."}`)
	errGroupChangeBody     = errors.New(
		`invalid group change body: provide {"name":"..."}, {"description":"..."} or {"closedToIdentityProvider":true}`,
	)
	errMemberBody = errors.New(`invalid member body: provide {"principalID":"prn-..."}`)
	errPageQuery  = errors.New("invalid page: limit is a number from 1 to 1000")
)

// errNoPrincipalStore reports a server whose store keeps no principals.
// Both SQL adapters keep them, so only a custom store without the port
// answers it.
var errNoPrincipalStore = errors.New("the store of this server keeps no principals")

// noWorkingBreakGlassMessage is the answer of a change that leaves too few
// working break-glass accounts.
const noWorkingBreakGlassMessage = "The change leaves too few working break-glass accounts. " +
	"Add or enable a working break-glass account, then try again. " +
	"See the break-glass accounts guide."

// principalResponse is one principal on the wire. Times are UTC in RFC 3339
// with nanoseconds, the wire form of the other installation routes. Source
// is local, ldap or scim (ADR 55). GroupCount is the count of its current
// memberships: its groups come from their own paged route. A null
// disabledAt means that the inactivity disable did not end the principal
// (ADR 53); POST /api/server/principals/{id}/disable sets it and POST
// /api/server/principals/{id}/enable clears it.
// TemporaryAdministrator is true for a temporary administrator that still
// works, with its fixed expiry in TemporaryExpiresAt, so the console shows
// a banner for it. A true flag with a null expiry means that the server could
// not read the temporary administrator records after a committed write, and
// marked each person to be safe. Both stay empty for every other principal.
//
// Contract: never remove or rename these fields. The console and the
// clients read only this API, and they update on their own schedule.
type principalResponse struct {
	ID          string  `json:"id"`
	Subject     string  `json:"subject"`
	DisplayName string  `json:"displayName"`
	Kind        string  `json:"kind"`
	Source      string  `json:"source"`
	CreatedAt   string  `json:"createdAt"`
	UpdatedAt   string  `json:"updatedAt"`
	DisabledAt  *string `json:"disabledAt"`
	// Namespace is empty for a principal of the installation, and names the
	// namespace of a service principal of a namespace.
	Namespace string `json:"namespace"`
	// Name is the short name of a service principal of a namespace, unique in
	// that namespace. It is empty for each other principal.
	Name       string `json:"name"`
	GroupCount int64  `json:"groupCount"`
	// TemporaryAdministrator and TemporaryExpiresAt name a working
	// temporary administrator and its fixed expiry. A true flag with a null
	// expiry means that the server could not read the records and marked the
	// person to be safe. A false flag means the principal is no temporary
	// administrator.
	TemporaryAdministrator bool    `json:"temporaryAdministrator"`
	TemporaryExpiresAt     *string `json:"temporaryExpiresAt"`
}

// groupResponse is one group on the wire. A group whose source is not local
// refuses membership changes through the API with 409. MemberCount is the
// count of its current members. Protected reports whether the group holds, on
// the installation or on a principal of the installation, a sensitive action
// or a data action that the roles viewer and auditor do not hold. It counts the grants of the
// group, without the grants of its members. A
// read that cannot check the group answers an error, never false.
//
// Contract: never remove or rename these fields.
type groupResponse struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
	MemberCount int64  `json:"memberCount"`
	// ClosedToIdentityProvider is true when the identity provider may not
	// add members to the group.
	ClosedToIdentityProvider bool `json:"closedToIdentityProvider"`
	Protected                bool `json:"protected"`
	// ProtectedBy names one grant that makes the group protected. It is null
	// when the group is not protected, when the caller may not read the
	// grant or a principal of its act-as path, and when the server stored a
	// write but could not check the group afterward: the group then shows as
	// protected with no cause.
	ProtectedBy *protectionCauseResponse `json:"protectedBy"`
	// IdentityProviderTrust names who marked the group as trusted from the
	// identity provider and when. It is null when the group is not trusted, and
	// when the server stored a write but could not read the group afterward.
	IdentityProviderTrust *groupTrustResponse `json:"identityProviderTrust"`
}

// protectionCauseResponse is one grant that makes a group protected, on the
// wire: the grant, the action that it gives and the object of the
// action. ActAs holds the IDs of the service principals that the group acts
// as to reach the grant, in order. It is empty when the group holds the
// grant itself.
//
// Contract: never remove or rename these fields.
type protectionCauseResponse struct {
	GrantID string   `json:"grantID"`
	Action  string   `json:"action"`
	Object  string   `json:"object"`
	ActAs   []string `json:"actAs"`
	// DisabledPrincipals holds the sorted IDs of the disabled service
	// principals that the group acts as, on any path. They give nothing now.
	// The flag and the check of a member add count them, because the server
	// can enable them. An ID that the caller may not read is left out.
	DisabledPrincipals []string `json:"disabledPrincipals"`
}

// protection is the protected flag of a group with the cause of the flag on
// the wire. The cause is nil when the group is not protected, when a failed
// check of a stored group answers protected, and when the caller may not
// read the cause. object is the object of the action of the cause.
type protection struct {
	protected bool
	cause     *protectionCauseResponse
	object    identity.Object
}

// protectionOf returns the protected flag of the group of reach with its
// cause. An error of the check returns the error and no flag.
func protectionOf(ctx context.Context, reach access.Reach) (protection, error) {
	var (
		cause  *protectionCauseResponse
		object identity.Object
	)

	protected, err := reach.ProtectedBy(ctx, func(grantID string, held access.HeldAction, actAs []string) {
		if actAs == nil {
			actAs = []string{}
		}

		object = held.Object
		cause = &protectionCauseResponse{
			GrantID: grantID, Action: string(held.Action), Object: held.Object.String(), ActAs: actAs,
			DisabledPrincipals: reach.DisabledPrincipals(),
		}
	})
	if err != nil {
		return protection{protected: false, cause: nil, object: identity.Object{}}, err
	}

	return protection{protected: protected, cause: cause, object: object}, nil
}

// causeReadCheck is one action on one object that a caller must hold to
// read the cause of a protected group.
type causeReadCheck struct {
	action identity.Action
	object identity.Object
}

// readableProtection returns p without its cause when caller may not read
// each part of the cause: the grant, through the read action of the object
// of the grant, and each service principal of the act-as path, through
// server:read-principals on the principal. It leaves out each disabled
// principal that caller may not read. The protected flag stays. A
// handler with no authorizer leaves the cause out. A denial leaves the cause
// out. Any other error of the authorizer answers that error.
func (h *Handler) readableProtection(
	ctx context.Context, caller identity.Principal, p protection,
) (protection, error) {
	if p.cause == nil {
		return p, nil
	}

	hidden := protection{protected: p.protected, cause: nil, object: identity.Object{}}

	if h.authz == nil {
		return hidden, nil
	}

	actions, known := grantAccessActions(p.object)
	if !known {
		return hidden, nil
	}

	checks := []causeReadCheck{{action: actions.read, object: p.object}}

	for _, id := range p.cause.ActAs {
		checks = append(checks, causeReadCheck{
			action: identity.ActionServerReadPrincipals, object: identity.PrincipalObject(id),
		})
	}

	for i := range checks {
		err := identity.Probe(ctx, h.authz, caller, checks[i].action, checks[i].object)
		if errors.Is(err, identity.ErrDenied) {
			return hidden, nil
		}

		if err != nil {
			return protection{}, fmt.Errorf("check the read of the cause of a protected group: %w", err)
		}
	}

	return h.readableDisabled(ctx, caller, p)
}

// readableDisabled returns p with the disabled principals of its cause that
// caller may read. The batch of a list can share the cause, so it changes a
// copy.
func (h *Handler) readableDisabled(
	ctx context.Context, caller identity.Principal, p protection,
) (protection, error) {
	cause := *p.cause
	cause.DisabledPrincipals = []string{}

	for _, id := range p.cause.DisabledPrincipals {
		err := h.authz.Authorize(ctx, caller, identity.ActionServerReadPrincipals, identity.PrincipalObject(id))
		if errors.Is(err, identity.ErrDenied) {
			continue
		}

		if err != nil {
			return protection{}, fmt.Errorf("check the read of a disabled principal: %w", err)
		}

		cause.DisabledPrincipals = append(cause.DisabledPrincipals, id)
	}

	p.cause = &cause

	return p, nil
}

// memberResponse is one member of a group on the wire.
//
// Contract: never remove or rename these fields.
type memberResponse struct {
	AddedAt   string            `json:"addedAt"`
	Principal principalResponse `json:"principal"`
}

// principalListResponse, groupListResponse and memberListResponse wrap one
// page of a list. Total is the count of every row that matches the prefix
// and the kind, on every page. NextCursor is empty on the last page.
type principalListResponse struct {
	Principals []principalResponse `json:"principals"`
	NextCursor string              `json:"nextCursor"`
	Total      int64               `json:"total"`
}

// agentPrincipalResponse is one agent record on the wire: the principal with
// the IDs of its sponsors, the ID of its creator and its ceiling grants.
//
// Contract: never remove or rename these fields.
type agentPrincipalResponse struct {
	principalResponse

	Sponsors      []string        `json:"sponsors"`
	Creator       string          `json:"creator"`
	CeilingGrants []grantResponse `json:"ceilingGrants"`
}

// agentPrincipalListResponse wraps one page of agent records. Total is the
// count of every agent, on every page. NextCursor is empty on the last page.
type agentPrincipalListResponse struct {
	Principals []agentPrincipalResponse `json:"principals"`
	NextCursor string                   `json:"nextCursor"`
	Total      int64                    `json:"total"`
}

type groupListResponse struct {
	Groups     []groupResponse `json:"groups"`
	NextCursor string          `json:"nextCursor"`
	Total      int64           `json:"total"`
}

type memberListResponse struct {
	Members    []memberResponse `json:"members"`
	NextCursor string           `json:"nextCursor"`
	Total      int64            `json:"total"`
}

// createPrincipalRequest is the body of a principal create.
type createPrincipalRequest struct {
	Subject     *string `json:"subject"`
	DisplayName *string `json:"displayName"`
	Kind        *string `json:"kind"`
}

// changePrincipalRequest is the body of a principal change. A missing field
// keeps its value.
type changePrincipalRequest struct {
	DisplayName *string `json:"displayName"`
}

// createGroupRequest is the body of a group create.
type createGroupRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

// changeGroupRequest is the body of a group change. A missing field keeps
// its value. ClosedToIdentityProvider sets the switch of the group: true
// closes the group to the identity provider.
type changeGroupRequest struct {
	Name                     *string `json:"name"`
	Description              *string `json:"description"`
	ClosedToIdentityProvider *bool   `json:"closedToIdentityProvider"`
}

// addMemberRequest is the body of a member add.
type addMemberRequest struct {
	PrincipalID *string `json:"principalID"`
}

// wireTime formats t for the wire.
func wireTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func principalOf(p principal.Principal) principalResponse {
	return principalResponse{
		ID:                     p.ID,
		Subject:                p.Subject,
		DisplayName:            p.DisplayName,
		Kind:                   string(p.Kind),
		Source:                 string(p.Source),
		CreatedAt:              wireTime(p.CreatedAt),
		UpdatedAt:              wireTime(p.UpdatedAt),
		DisabledAt:             optionalWireTime(p.DisabledAt),
		Namespace:              p.Namespace.String(),
		Name:                   p.Name(),
		GroupCount:             p.GroupCount,
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     nil,
	}
}

// markTempAdmin sets the banner flag on each principal of the installation
// in body that still works as a temporary administrator. Without a reader
// the body passes through unchanged. It reads every record once, not one
// per principal. Only persons are marked: only a person holds a record. A
// failed read returns the error, so the handler answers 500.
func (h *Handler) markTempAdmin(ctx context.Context, body any) (any, error) {
	if h.tempAdmins == nil || !holdsPrincipals(body) {
		return body, nil
	}

	records, err := h.tempAdmins.ListTempAdmins(ctx)
	if err != nil {
		return nil, err
	}

	active := activeTempAdmins(records, h.now())

	mark := func(res principalResponse) principalResponse {
		return markOneTempAdmin(res, active)
	}

	switch v := body.(type) {
	case principalResponse:
		return mark(v), nil
	case principalListResponse:
		return markTempAdminPage(v, mark), nil
	case agentPrincipalListResponse:
		return markTempAdminAgents(v, mark), nil
	case memberResponse:
		v.Principal = mark(v.Principal)

		return v, nil
	case memberListResponse:
		return markTempAdminMembers(v, mark), nil
	default:
		return body, nil
	}
}

// holdsPrincipals reports whether body is a body that carries principals, so
// that the read of the records is for a body that needs it.
func holdsPrincipals(body any) bool {
	switch body.(type) {
	case principalResponse, principalListResponse, agentPrincipalListResponse, memberResponse, memberListResponse:
		return true
	default:
		return false
	}
}

// activeTempAdmins answers the records that work at now, by principal ID,
// so a new person with the subject of an old record is not marked.
func activeTempAdmins(records []tempadmin.TempAdmin, now time.Time) map[string]tempadmin.TempAdmin {
	active := make(map[string]tempadmin.TempAdmin, len(records))

	for i := range records {
		if records[i].ActiveAt(now) {
			active[records[i].PrincipalID] = records[i]
		}
	}

	return active
}

// markOneTempAdmin sets the banner flag on one principal that still works
// as a temporary administrator. Only persons are marked.
func markOneTempAdmin(res principalResponse, active map[string]tempadmin.TempAdmin) principalResponse {
	if res.Kind != string(principal.KindPerson) {
		return res
	}

	rec, ok := active[res.ID]
	if !ok {
		return res
	}

	at := wireTime(rec.ExpiresAt)
	res.TemporaryAdministrator = true
	res.TemporaryExpiresAt = &at

	return res
}

// markTempAdminPage sets the banner flag on each principal of one page.
func markTempAdminPage(
	v principalListResponse, mark func(principalResponse) principalResponse,
) principalListResponse {
	for i := range v.Principals {
		v.Principals[i] = mark(v.Principals[i])
	}

	return v
}

// markTempAdminAgents sets the banner flag on each agent record of one page.
func markTempAdminAgents(
	v agentPrincipalListResponse, mark func(principalResponse) principalResponse,
) agentPrincipalListResponse {
	for i := range v.Principals {
		v.Principals[i].principalResponse = mark(v.Principals[i].principalResponse)
	}

	return v
}

// markTempAdminMembers sets the banner flag on each member principal of one
// page.
func markTempAdminMembers(
	v memberListResponse, mark func(principalResponse) principalResponse,
) memberListResponse {
	for i := range v.Members {
		v.Members[i].Principal = mark(v.Members[i].Principal)
	}

	return v
}

// groupOf returns one group on the wire with its protected flag and the
// cause of the flag.
func groupOf(g principal.Group, p protection, trust principal.GroupTrust) groupResponse {
	return groupResponse{
		ID:                       g.ID,
		Name:                     g.Name,
		Description:              g.Description,
		Source:                   string(g.Source),
		CreatedAt:                wireTime(g.CreatedAt),
		UpdatedAt:                wireTime(g.UpdatedAt),
		MemberCount:              g.MemberCount,
		ClosedToIdentityProvider: g.ClosedToIdentityProvider,
		Protected:                p.protected,
		ProtectedBy:              p.cause,
		IdentityProviderTrust:    groupTrustOf(trust),
	}
}

// protectedGroupOf returns one group on the wire with its protected flag. A
// failed check answers its error, so the route answers an error, never a
// false flag.
func (h *Handler) protectedGroupOf(
	ctx context.Context, caller identity.Principal, g principal.Group,
) (groupResponse, error) {
	reach, err := access.GroupTargetReachOf(ctx, h.reach, g.ID)
	if err != nil {
		return groupResponse{}, err
	}

	p, err := protectionOf(ctx, reach)
	if err != nil {
		return groupResponse{}, err
	}

	p, err = h.readableProtection(ctx, caller, p)
	if err != nil {
		return groupResponse{}, err
	}

	trusts, err := h.principals.GroupTrusts(ctx, []string{g.ID})
	if err != nil {
		return groupResponse{}, err
	}

	return groupOf(g, p, trusts[g.ID]), nil
}

// storedGroupOf returns one stored group on the wire with its protected
// flag. The write is stored, so the answer must match the stored state: a
// failed check answers protected, the fail-closed value of access.Protected.
func (h *Handler) storedGroupOf(ctx context.Context, caller identity.Principal, g principal.Group) groupResponse {
	body, err := h.protectedGroupOf(ctx, caller, g)
	if err != nil {
		// The cause is the error type only: the text of a store error can hold
		// driver text, and the log must not carry it.
		h.logger.WarnContext(ctx, "the protected check of a stored group failed",
			slog.String("group", g.ID), slog.String("cause", causeType(err)))

		return groupOf(g, protection{protected: true, cause: nil, object: identity.Object{}}, principal.GroupTrust{})
	}

	return body
}

// protectedGroupsOf returns one page of groups on the wire with the
// protected flag of each. It checks the whole page with one ProtectedGroups
// call. A failed check of one group answers its error, so the route answers
// an error, never a false flag.
func (h *Handler) protectedGroupsOf(
	ctx context.Context, caller identity.Principal, page principal.Page[principal.Group],
) (groupListResponse, error) {
	ids := make([]string, 0, len(page.Items))
	for i := range page.Items {
		ids = append(ids, page.Items[i].ID)
	}

	reaches, err := access.GroupReaches(ctx, h.reach, ids)
	if err != nil {
		return groupListResponse{}, err
	}

	flags := make(map[string]protection, len(reaches))

	for id, reach := range reaches {
		p, err := protectionOf(ctx, reach)
		if err != nil {
			return groupListResponse{}, fmt.Errorf("protected flag of group %q: %w", id, err)
		}

		p, err = h.readableProtection(ctx, caller, p)
		if err != nil {
			return groupListResponse{}, fmt.Errorf("protected flag of group %q: %w", id, err)
		}

		flags[id] = p
	}

	trusts, trustErr := h.principals.GroupTrusts(ctx, ids)
	if trustErr != nil {
		return groupListResponse{}, trustErr
	}

	return groupsWithFlags(page, flags, trusts)
}

// groupsWithFlags returns page on the wire with the flag of each group from
// flags and its trust from trusts. A group with no flag answers an error, never
// a false flag. A group with no trust is not trusted.
func groupsWithFlags(
	page principal.Page[principal.Group], flags map[string]protection, trusts map[string]principal.GroupTrust,
) (groupListResponse, error) {
	out := groupListResponse{
		Groups: make([]groupResponse, 0, len(page.Items)), NextCursor: page.NextCursor, Total: page.Total,
	}

	for i := range page.Items {
		// Defense in depth: ProtectedGroups answers a flag for each ID or an
		// error. This check stays so that a missing flag never shows as false.
		g := &page.Items[i]

		protected, ok := flags[g.ID]
		if !ok {
			return groupListResponse{}, fmt.Errorf("protected flag of group %q: %w", g.ID, access.ErrInvalid)
		}

		out.Groups = append(out.Groups, groupOf(*g, protected, trusts[g.ID]))
	}

	return out, nil
}

// Route paths of the principals and the groups.
const (
	principalsPath = "/api/server/principals"
	principalPath  = "/api/server/principals/{id}"
	groupsPath     = "/api/server/groups"
	groupPath      = "/api/server/groups/{id}"
	membersPath    = "/api/server/groups/{id}/members"
)

// principalResult is the answer of one principal or group operation: the
// status and the body of a success, and the record that a change acted on,
// for its audit entry. A nil body answers the status alone.
type principalResult struct {
	body   any
	object string
	status int
}

// principalOp is one principal or group operation. It answers its result,
// or an error with the result so far: a change names its record in both. e
// is the audit entry of the caller, which a change hands to the Service.
type principalOp func(
	w http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, p identity.Principal,
) (principalResult, error)

// servePrincipalRead adapts a read to a route handler: it finds the
// principal service, runs op and writes its answer or its error.
func (h *Handler) servePrincipalRead(op principalOp) RouteHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
		var none audit.Entry

		res, err := h.runPrincipalOp(w, r, op, &call{p: p, obj: identity.Object{}, e: none})
		if err != nil {
			h.appendInstallationReachRefusal(r, p, err)
			h.writeError(r.Context(), w, err)

			return
		}

		h.writePrincipalResult(w, r, res, readResult)
	}
}

// refusalWriter names the layer that writes the denied entry of a change
// that leaves too few working break-glass accounts.
type refusalWriter int

const (
	// refusalInHandler writes the denied entry in the handler, before the
	// answer. The handler keeps this entry for a write whose store does not
	// write it in the transaction of the change.
	refusalInHandler refusalWriter = iota
	// refusalInStore: the store writes the denied entry in the transaction
	// of the refused write, so the handler writes no second entry.
	refusalInStore
)

// servePrincipalChange adapts a change to a route handler. The Service
// writes the success entry in the transaction of the change. A refused
// change writes one failure entry here, and a lost failure entry is logged
// and counted. A refusal that leaves too few working break-glass accounts
// writes one denied entry in the layer that refusal says and no failure
// entry. A group write writes that entry in the store. So does a refusal of a
// principal of a namespace that the installation grants do not reach.
func (h *Handler) servePrincipalChange(action identity.Action, op principalOp) RouteHandler {
	return h.servePrincipalChangeWithRefusal(action, op, refusalInHandler)
}

// servePrincipalGroupChange is servePrincipalChange for a group write whose
// store writes the denied entry of a break-glass refusal in its transaction.
func (h *Handler) servePrincipalGroupChange(action identity.Action, op principalOp) RouteHandler {
	return h.servePrincipalChangeWithRefusal(action, op, refusalInStore)
}

// servePrincipalChangeWithRefusal is servePrincipalChange with the layer that
// writes the denied entry of a break-glass refusal.
func (h *Handler) servePrincipalChangeWithRefusal(
	action identity.Action, op principalOp, refusal refusalWriter,
) RouteHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
		res, err := h.runPrincipalOp(w, r, op, &call{p: p, obj: identity.Object{}, e: callerEntry(r, p, action)})
		if err == nil {
			h.revokeLostMakers(r, p, action, res.object)
			h.writePrincipalResult(w, r, res, committedWrite)

			return
		}

		if errors.Is(err, principal.ErrNoWorkingBreakGlass) {
			if refusal == refusalInHandler {
				err = h.handlerRefusalError(r, p, action, res.object, err)
			}

			h.writeError(r.Context(), w, err)

			return
		}

		if h.appendInstallationReachRefusal(r, p, err) {
			h.writeError(r.Context(), w, err)

			return
		}

		if refusal == refusalInStore && res.object != "" {
			h.logger.WarnContext(r.Context(), "the group write failed",
				slog.String("action", string(action)), slog.String("object", res.object),
				slog.String("cause", causeType(err)))
		}

		h.writeError(r.Context(), w, err)

		if res.object != "" && h.principals != nil {
			h.appendServerChangeReason(r, p, serverChange{
				at: h.principals.Now(), action: action, object: res.object, outcome: changeOutcome(err),
			}, refusalReason(err))
		}
	}
}

// handlerRefusalError writes the denied entry of a break-glass refusal and
// returns the error to answer: the refusal, or the error of a failed append.
func (h *Handler) handlerRefusalError(
	r *http.Request, p identity.Principal, action identity.Action, object string, refusalErr error,
) error {
	appendErr := h.appendBreakGlassRefusal(r, p, action, object)
	if appendErr == nil {
		return refusalErr
	}

	h.logger.WarnContext(r.Context(), "the break-glass refusal entry was not written",
		slog.String("action", string(action)), slog.String("object", object),
		slog.String("cause", causeType(appendErr)))

	return appendErr
}

// runPrincipalOp runs op and answers its result and its error. It writes
// nothing, so that the caller can write an audit entry before the answer.
func (h *Handler) runPrincipalOp(
	w http.ResponseWriter, r *http.Request, op principalOp, c *call,
) (principalResult, error) {
	if h.principals == nil {
		return principalResult{body: nil, object: "", status: 0}, errNoPrincipalStore
	}

	return op(w, r, h.principals, c.e, c.p)
}

// resultKind says whether a result follows a read or a committed write.
type resultKind int

const (
	// readResult follows a read: nothing was stored.
	readResult resultKind = iota
	// committedWrite follows a write that the store has committed.
	committedWrite
)

// writePrincipalResult writes the status and the body of a success. A body
// that holds principals carries the banner flag of each working temporary
// administrator. kind says whether the result follows a committed write.
// A failed flag read answers 500 with the usual error body
// for a read. After a committed write it answers the stored principal, each
// person marked (fail closed), and logs a warning.
func (h *Handler) writePrincipalResult(w http.ResponseWriter, r *http.Request, res principalResult, kind resultKind) {
	if res.body == nil {
		w.WriteHeader(res.status)

		return
	}

	marked, err := h.markTempAdmin(r.Context(), res.body)
	if err != nil {
		// A read cannot have stored anything: it answers the error. The
		// caller says whether the result follows a committed write.
		if kind == readResult {
			h.writeError(r.Context(), w, err)

			return
		}

		// The write is stored, so the answer must match the stored state.
		// Fail closed: each person of the body is marked as a temporary
		// administrator, the safe direction for a banner. The log holds the
		// error type only: the text of a store error can hold driver text.
		h.logger.WarnContext(r.Context(), "the temporary administrator read failed after a principal write",
			slog.String("principal", res.object), slog.String("cause", causeType(err)))

		marked = markAllTempAdmin(res.body)
	}

	h.writeJSON(r.Context(), w, res.status, marked)
}

// markAllTempAdmin sets the banner flag on each person of a body that holds
// principals, with no expiry time. It is the fail-closed answer when the read
// of the records failed: it never hides a temporary administrator.
func markAllTempAdmin(body any) any {
	mark := func(res principalResponse) principalResponse {
		if res.Kind == string(principal.KindPerson) {
			res.TemporaryAdministrator = true
		}

		return res
	}

	switch v := body.(type) {
	case principalResponse:
		return mark(v)
	case principalListResponse:
		return markTempAdminPage(v, mark)
	case agentPrincipalListResponse:
		return markTempAdminAgents(v, mark)
	case memberResponse:
		v.Principal = mark(v.Principal)

		return v
	case memberListResponse:
		return markTempAdminMembers(v, mark)
	default:
		return body
	}
}

// ok returns the result of a success.
func ok(status int, body any, object string) principalResult {
	return principalResult{body: body, object: object, status: status}
}

// failed returns the result of a failure of a change of object.
func failed(object string) principalResult {
	return principalResult{body: nil, object: object, status: 0}
}

// principalRoutes returns the principal rows of the route table.
func (h *Handler) principalRoutes() []Route {
	read := []identity.Action{identity.ActionServerReadPrincipals}
	manage := []identity.Action{identity.ActionServerManagePrincipals}

	return []Route{
		authorizedRoute(http.MethodPost, principalsPath, manage, resolveServer,
			h.servePrincipalChange(identity.ActionServerManagePrincipals, h.createPrincipal)),
		authorizedRoute(http.MethodGet, principalsPath, read, resolveServer,
			h.servePrincipalRead(h.listPrincipals)),
		authorizedRoute(http.MethodGet, principalPath, read, resolveServer,
			h.servePrincipalRead(h.getPrincipal)),
		authorizedRoute(http.MethodPatch, principalPath, manage, resolveServer,
			h.servePrincipalChange(identity.ActionServerManagePrincipals, h.changePrincipal)),
		authorizedRoute(http.MethodDelete, principalPath, manage, resolveServer,
			h.servePrincipalChange(identity.ActionServerManagePrincipals, h.deletePrincipal)),
		authorizedRoute(http.MethodGet, principalPath+"/groups", read, resolveServer,
			h.servePrincipalRead(h.listGroupsOfPrincipal)),
		authorizedRoute(http.MethodPost, principalPath+"/enable", manage, resolveServer,
			h.servePrincipalChange(identity.ActionServerManagePrincipals, h.enablePrincipal)),
		authorizedRoute(http.MethodPost, principalPath+"/disable", manage, resolveServer,
			h.servePrincipalChange(identity.ActionServerManagePrincipals, h.disablePrincipal)),
	}
}

// groupRoutes returns the group, membership and group trust rows of the route
// table.
func (h *Handler) groupRoutes() []Route {
	read := []identity.Action{identity.ActionServerReadPrincipals}
	manage := []identity.Action{identity.ActionServerManageGroups}

	return append([]Route{
		authorizedRoute(http.MethodPost, groupsPath, manage, resolveServer,
			h.servePrincipalChange(identity.ActionServerManageGroups, h.createGroup)),
		authorizedRoute(http.MethodGet, groupsPath, read, resolveServer,
			h.servePrincipalRead(h.listGroups)),
		authorizedRoute(http.MethodGet, groupPath, read, resolveServer,
			h.servePrincipalRead(h.getGroup)),
		authorizedRoute(http.MethodPatch, groupPath, manage, resolveServer,
			h.servePrincipalChange(identity.ActionServerManageGroups, h.changeGroup)),
		authorizedRoute(http.MethodDelete, groupPath, manage, resolveServer,
			h.fresh(identity.ActionServerManageGroups,
				h.servePrincipalGroupChange(identity.ActionServerManageGroups, deleteGroup))),
		authorizedRoute(http.MethodGet, membersPath, read, resolveServer,
			h.servePrincipalRead(listMembers)),
		authorizedRoute(http.MethodPost, membersPath, manage, resolveServer,
			h.fresh(identity.ActionServerManageGroups,
				h.servePrincipalChange(identity.ActionServerManageGroups, addMember))),
		authorizedRoute(http.MethodDelete, membersPath+"/{principal}", manage, resolveServer,
			h.fresh(identity.ActionServerManageGroups,
				h.servePrincipalGroupChange(identity.ActionServerManageGroups, removeMember))),
	}, h.groupTrustRoutes()...)
}

// decodeStrict reads one JSON object from r into dst with no unknown field
// and nothing after it. Any failure answers bad.
func decodeStrict(w http.ResponseWriter, r *http.Request, dst any, bad error) error {
	return decodeStrictUpTo(w, r, maxPrincipalBodyBytes, dst, bad)
}

// decodeStrictUpTo is decodeStrict with the limit of the route.
func decodeStrictUpTo(w http.ResponseWriter, r *http.Request, limit int64, dst any, bad error) error {
	body, err := readBodyUpTo(w, r, limit, bad)
	if err != nil {
		return err
	}

	return decodeBody(body, dst, bad)
}

// readBody reads the body of r under the limit of a request body. It
// answers errBodyTooLarge over the limit, and bad when the read fails.
func readBody(w http.ResponseWriter, r *http.Request, bad error) ([]byte, error) {
	return readBodyUpTo(w, r, maxPrincipalBodyBytes, bad)
}

// bodyTooLargeError reports a request body longer than limit bytes. The limit
// is the one of the route that read the body, so the answer names it.
type bodyTooLargeError struct {
	limit int64
}

// Error returns the sentence of the error, with the limit of the route.
func (e *bodyTooLargeError) Error() string {
	return fmt.Sprintf("request body too large: the limit is %d bytes", e.limit)
}

// errBodyTooLarge returns the error of a body longer than limit bytes.
func errBodyTooLarge(limit int64) error {
	return &bodyTooLargeError{limit: limit}
}

// classifyBodyTooLarge maps the error of a body over the limit of its route to
// 413 with the limit. Every route that reads a bounded body answers through it.
func classifyBodyTooLarge(err error) (failure, bool) {
	tooLarge, ok := errors.AsType[*bodyTooLargeError](err)
	if !ok {
		return fail(0, ""), false
	}

	return failCoded(http.StatusRequestEntityTooLarge, tooLarge.Error(), errcode.RequestBodyTooLarge,
		errcode.Quantity("maxBytes", tooLarge.limit)), true
}

// readBodyUpTo is readBody with the limit of the route.
func readBodyUpTo(w http.ResponseWriter, r *http.Request, limit int64, bad error) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if tooLarge, isLimit := errors.AsType[*http.MaxBytesError](err); isLimit && tooLarge.Limit > 0 {
		return nil, errBodyTooLarge(limit)
	}

	if err != nil {
		return nil, bad
	}

	return body, nil
}

// decodeBody decodes body into dst as decodeStrict does: one JSON value
// with no unknown field, else bad.
func decodeBody(body []byte, dst any, bad error) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()

	if decErr := dec.Decode(dst); decErr != nil {
		return bad
	}

	if tailErr := dec.Decode(&struct{}{}); !errors.Is(tailErr, io.EOF) {
		return bad
	}

	return nil
}

// decodeChange reads a change body into dst like decodeStrict, and answers
// bad when empty reports that the body sets no field.
func decodeChange(w http.ResponseWriter, r *http.Request, dst any, bad error, empty func() bool) error {
	if err := decodeStrict(w, r, dst, bad); err != nil {
		return err
	}

	if empty() {
		return bad
	}

	return nil
}

// pageRequest reads the query parameters limit, cursor and prefix of a
// list route. A limit that is not a number answers 400.
func pageRequest(r *http.Request) (principal.PageRequest, error) {
	req, err := cursorPage(r)
	if err != nil {
		return principal.PageRequest{}, err
	}

	req.Prefix = queryOf(r).Get("prefix")

	return req, nil
}

// cursorPage reads the query parameters limit and cursor of a list route
// that takes no prefix. A limit that is not a number answers 400.
func cursorPage(r *http.Request) (principal.PageRequest, error) {
	q := queryOf(r)
	req := principal.PageRequest{Prefix: "", Cursor: q.Get("cursor"), Limit: 0}

	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return principal.PageRequest{}, errPageQuery
		}

		req.Limit = n
	}

	return req, nil
}

// createPrincipal serves POST /api/server/principals: it answers 201 with
// the new principal. A taken subject answers 409. A bad or reserved subject,
// a kind that this route does not make or a bad body answers 400.
func (h *Handler) createPrincipal(
	w http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, _ identity.Principal,
) (principalResult, error) {
	var req createPrincipalRequest
	if err := decodeStrict(w, r, &req, errPrincipalBody); err != nil {
		return failed("principals"), err
	}

	if req.Subject == nil || req.Kind == nil {
		return failed("principals"), errPrincipalBody
	}

	kind, err := principal.ParseKind(*req.Kind)
	if err != nil {
		return failed("principals"), err
	}

	// An agent record comes from the model connect request, with its
	// sponsors. This route makes a person, a service and a workload only. The
	// answer names the route that lists the principals of one kind, so that a
	// caller can read the agent records that the server makes.
	if kind == principal.KindAgent {
		return failed("principals"), fmt.Errorf(
			"%w: the kind %q is not one that this route makes. "+
				"To list the principals of a kind, send GET /api/server/principals?kind=agent",
			principal.ErrInvalid, kind,
		)
	}

	if hidden := refuseHiddenPtr("displayName", req.DisplayName); hidden != nil {
		return failed("principals"), hidden
	}

	in := principal.Input{Subject: *req.Subject, DisplayName: "", Kind: kind}
	if req.DisplayName != nil {
		in.DisplayName = *req.DisplayName
	}

	p, err := svc.CreatePrincipal(r.Context(), e, in)
	if err != nil {
		return failed("principals"), err
	}

	return ok(http.StatusCreated, principalOf(p), principal.Ref(p.ID)), nil
}

// listPrincipals serves GET /api/server/principals: one page, ordered by
// subject. The query parameter kind keeps the principals of one kind and the
// query parameter source keeps the principals of one source. An unknown kind
// or source answers 400. The kind agent answers each agent record with its
// sponsors, its creator and its ceiling grants.
func (h *Handler) listPrincipals(
	_ http.ResponseWriter, r *http.Request, svc *principal.Service, _ audit.Entry, caller identity.Principal,
) (principalResult, error) {
	req, err := pageRequest(r)
	if err != nil {
		return failed(""), err
	}

	q := queryOf(r)
	kind := principal.Kind(q.Get("kind"))

	page, err := svc.ListPrincipalsAs(r.Context(), caller, req, kind, principal.Source(q.Get("source")))
	if err != nil {
		return failed(""), err
	}

	if kind == principal.KindAgent {
		return h.agentPrincipalsOf(r.Context(), caller, svc, page)
	}

	out := principalListResponse{
		Principals: make([]principalResponse, 0, len(page.Items)), NextCursor: page.NextCursor, Total: page.Total,
	}
	for i := range page.Items {
		out.Principals = append(out.Principals, principalOf(page.Items[i]))
	}

	return ok(http.StatusOK, out, ""), nil
}

// agentPrincipalsOf answers the agent records of page with their sponsors,
// their creator and their ceiling grants, the grants of the two ceiling roles
// only. A ceiling grant is in the answer only when caller holds the read
// action of the access of its object: server:read-access for a grant on the
// installation, namespace:read-access for a grant on a namespace. A missing
// record or grant read answers an error, never a row without its sponsors: a
// reader sees the whole record or nothing.
func (h *Handler) agentPrincipalsOf(
	ctx context.Context, caller identity.Principal, svc *principal.Service, page principal.Page[principal.Principal],
) (principalResult, error) {
	if h.access == nil || svc == nil {
		return failed(""), errNoAccessStore
	}

	out := agentPrincipalListResponse{
		Principals: make([]agentPrincipalResponse, 0, len(page.Items)), NextCursor: page.NextCursor, Total: page.Total,
	}

	for i := range page.Items {
		p := page.Items[i]

		record, sponsors, err := svc.GetAgentRecord(ctx, p.ID)
		if err != nil {
			return failed(""), err
		}

		grants, err := h.access.GrantsOf(ctx, access.Subject{Kind: access.SubjectPrincipal, ID: p.ID})
		if err != nil {
			return failed(""), err
		}

		ids := make([]string, 0, len(sponsors))
		for _, sp := range sponsors {
			ids = append(ids, sp.SponsorID)
		}

		ceiling, err := h.readableCeilingGrants(ctx, caller, grants)
		if err != nil {
			return failed(""), err
		}

		out.Principals = append(out.Principals, agentPrincipalResponse{
			principalResponse: principalOf(p),
			Sponsors:          ids,
			Creator:           record.CreatorID,
			CeilingGrants:     ceiling,
		})
	}

	return ok(http.StatusOK, out, ""), nil
}

// readableCeilingGrants returns the grants of the two ceiling roles in grants
// that caller may read. The read action is server:read-access for a grant on
// the installation and namespace:read-access for a grant on a namespace. A
// grant on another kind of object is left out. A denial leaves the grant out.
// Any other error of the authorizer answers that error: the list fails closed
// and never shows a grant that it could not check.
func (h *Handler) readableCeilingGrants(
	ctx context.Context, caller identity.Principal, grants []access.Grant,
) ([]grantResponse, error) {
	if h.authz == nil {
		return nil, errNoAccessStore
	}

	out := make([]grantResponse, 0, len(grants))

	for i := range grants {
		if grants[i].Role != access.RoleAgentToolsRead && grants[i].Role != access.RoleAgentTools {
			continue
		}

		action, ok := ceilingReadAction(grants[i].Object)
		if !ok {
			continue
		}

		err := identity.Probe(ctx, h.authz, caller, action, grants[i].Object)
		if errors.Is(err, identity.ErrDenied) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("check the read of a ceiling grant: %w", err)
		}

		out = append(out, grantOf(grants[i]))
	}

	return out, nil
}

// ceilingReadAction returns the read action of the access of obj, the object
// of a ceiling grant: server:read-access for the installation and
// namespace:read-access for a namespace. Any other object reports false.
func ceilingReadAction(obj identity.Object) (identity.Action, bool) {
	kind, ok := access.KindOf(obj)
	if !ok {
		return "", false
	}

	if kind == access.ObjectInstallation {
		return identity.ActionServerReadAccess, true
	}

	if kind == access.ObjectNamespace {
		return identity.ActionNamespaceReadAccess, true
	}

	return "", false
}

// getPrincipal serves GET /api/server/principals/{id}. An unknown ID
// answers 404.
func (h *Handler) getPrincipal(
	_ http.ResponseWriter, r *http.Request, svc *principal.Service, _ audit.Entry, caller identity.Principal,
) (principalResult, error) {
	p, err := svc.GetPrincipal(r.Context(), r.PathValue("id"))
	if err != nil {
		return failed(""), err
	}

	if err := h.refuseInstallationReach(r.Context(), caller, identity.ActionServerReadPrincipals, p); err != nil {
		return failed(""), err
	}

	return ok(http.StatusOK, principalOf(p), ""), nil
}

// changePrincipal serves PATCH /api/server/principals/{id}: it changes the
// display name and answers 200 with the stored principal. A body that sets
// no field answers 400.
func (h *Handler) changePrincipal(
	w http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, caller identity.Principal,
) (principalResult, error) {
	object := principal.Ref(r.PathValue("id"))

	var req changePrincipalRequest

	err := decodeChange(w, r, &req, errPrincipalChangeBody, func() bool { return req.DisplayName == nil })
	if err != nil {
		return failed(object), err
	}

	if hidden := refuseHiddenPtr("displayName", req.DisplayName); hidden != nil {
		return failed(object), hidden
	}

	target, err := svc.GetPrincipal(r.Context(), r.PathValue("id"))
	if err != nil {
		return failed(object), err
	}

	err = h.refuseInstallationReach(r.Context(), caller, identity.ActionServerManagePrincipals, target)
	if err != nil {
		return failed(object), err
	}

	change := principal.Change{DisplayName: req.DisplayName}

	p, err := svc.UpdatePrincipal(r.Context(), e, caller, r.PathValue("id"), change)
	if err != nil {
		return failed(object), err
	}

	return ok(http.StatusOK, principalOf(p), object), nil
}

// deletePrincipal serves DELETE /api/server/principals/{id}: it ends the
// principal and its memberships, and answers 204. The rows stay for the
// access-review history. The last enabled break-glass account answers 409.
func (h *Handler) deletePrincipal(
	_ http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, caller identity.Principal,
) (principalResult, error) {
	object := principal.Ref(r.PathValue("id"))

	target, err := svc.GetPrincipal(r.Context(), r.PathValue("id"))
	if err != nil {
		return failed(object), err
	}

	err = h.refuseInstallationReach(r.Context(), caller, identity.ActionServerManagePrincipals, target)
	if err != nil {
		return failed(object), err
	}

	// The read only selects the method. If the flag changes after the read,
	// the store refuses: a plain delete of a break-glass row returns
	// ErrBreakGlassNeedsNotice, and a delete with notice of another row
	// returns ErrNotBreakGlass.
	run := svc.DeletePrincipal
	if target.BreakGlass {
		run = svc.DeleteBreakGlass
	}

	err = run(r.Context(), e, caller, r.PathValue("id"))
	if err != nil {
		if target.BreakGlass {
			h.warnBreakGlassDelete(r.Context(), r.PathValue("id"), err)
		}

		return failed(object), err
	}

	return ok(http.StatusNoContent, nil, object), nil
}

// warnBreakGlassDelete writes the Warn line of a refused delete of the
// break-glass account id, with the type of the cause.
func (h *Handler) warnBreakGlassDelete(ctx context.Context, id string, err error) {
	h.logger.WarnContext(
		ctx,
		"break-glass delete refused",
		slog.String("account", id),
		slog.String("cause", causeType(err)),
	)
}

// enablePrincipal serves POST /api/server/principals/{id}/enable: it
// enables a principal again after an inactivity disable and answers 200
// with the principal. The enable restores the use of the grants of the
// principal, so the caller must hold every action that they give. A
// principal that is not disabled answers 409.
func (h *Handler) enablePrincipal(
	_ http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, caller identity.Principal,
) (principalResult, error) {
	return h.switchPrincipal(r, svc, e, caller, svc.EnablePrincipal)
}

// switchPrincipal reads the principal, refuses it when the installation
// grants do not reach its namespace, runs the switch and answers 200 with the
// stored principal.
func (h *Handler) switchPrincipal(
	r *http.Request, svc *principal.Service, e audit.Entry, caller identity.Principal,
	run func(context.Context, audit.Entry, identity.Principal, string) error,
) (principalResult, error) {
	id := r.PathValue("id")
	object := principal.Ref(id)

	target, err := svc.GetPrincipal(r.Context(), id)
	if err != nil {
		return failed(object), err
	}

	err = h.refuseInstallationReach(r.Context(), caller, identity.ActionServerManagePrincipals, target)
	if err != nil {
		return failed(object), err
	}

	err = run(r.Context(), e, caller, id)
	if err != nil {
		return failed(object), err
	}

	p, err := svc.GetPrincipal(r.Context(), id)
	if err != nil {
		return failed(object), err
	}

	return ok(http.StatusOK, principalOf(p), object), nil
}

// disablePrincipal serves POST /api/server/principals/{id}/disable: it
// disables a principal and answers 200 with the principal. The write only
// narrows access, so it works in maintenance mode. The caller must hold every
// action that the grants of the principal give. A principal that is disabled
// answers 409, and so does the last enabled break-glass account.
func (h *Handler) disablePrincipal(
	_ http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, caller identity.Principal,
) (principalResult, error) {
	ctx := r.Context()
	id := r.PathValue("id")
	object := principal.Ref(id)
	target, err := svc.DisableTarget(ctx, caller, id)
	if err != nil {
		return failed(object), err
	}
	reachErr := h.refuseInstallationReach(ctx, caller, identity.ActionServerManagePrincipals, target)
	if reachErr != nil {
		return failed(object), reachErr
	}
	if _, err = principal.ParseKind(string(target.Kind)); err != nil {
		return failed(object), errStoredDisableKind
	}
	run := svc.DisablePrincipal
	if target.BreakGlass {
		run = svc.DisableBreakGlass
	}
	if err = run(ctx, e, caller, id); err != nil {
		if target.BreakGlass {
			h.logger.WarnContext(
				ctx,
				"break-glass disable refused",
				slog.String("account", id),
				slog.String("cause", causeType(err)),
			)
		}
		return failed(object), err
	}
	p, err := svc.GetPrincipal(ctx, id)
	if err != nil {
		// The transaction already recorded success. A response read failure
		// must not add a second entry for the committed disable.
		return failed(""), err
	}
	return ok(http.StatusOK, principalOf(p), object), nil
}

// reachReasonSetting is the audit reason of an installation reach refusal
// when the setting is false. A failed read has the reason of a failed
// decision.
const reachReasonSetting = "setting " + access.SettingInstallationGrantsReachNamespaces + " is false"

// installationReachError is the error of refuseInstallationReach. It
// unwraps to the denial, which answers 403, and carries the audit reason of
// the one denied entry that the route writes.
type installationReachError struct {
	denied identity.DeniedError
	reason string
}

func (e *installationReachError) Error() string { return e.denied.Error() }

func (e *installationReachError) Unwrap() error { return &e.denied }

// refuseInstallationReach refuses a principal of a namespace when a grant on
// the installation does not reach namespaces. It returns nil for a principal
// of the installation or when the setting holds. A failed read denies, and
// so does a handler with no access service (fail closed). The setting does not
// limit the bootstrap administrator token.
func (h *Handler) refuseInstallationReach(
	ctx context.Context, caller identity.Principal, action identity.Action, p principal.Principal,
) error {
	// The bootstrap administrator token bypasses the reach setting because it
	// must always be able to recover installation access, including principal
	// operations on namespace-scoped principals, even when the setting is false
	// or unreadable. The route gate and authorizer still evaluate the token.
	if caller.Admin || p.Namespace == "" {
		return nil
	}

	reason := denials.ReasonFailed

	if h.access != nil {
		reaches, err := h.access.Authorizer().GrantsReachNamespaces(ctx)
		if err == nil && reaches {
			return nil
		}

		if err == nil {
			reason = reachReasonSetting
		} else {
			reason = denials.FailureReason(err)
		}
	}

	return &installationReachError{
		denied: identity.DeniedError{Subject: "", Action: action, Object: identity.NamespaceObject(p.Namespace)},
		reason: reason,
	}
}

// appendInstallationReachRefusal writes the one denied entry of an
// installation reach refusal on the principal of the path, best effort, and
// returns true. It writes nothing and returns false for any other error.
func (h *Handler) appendInstallationReachRefusal(r *http.Request, p identity.Principal, err error) bool {
	refusal, ok := errors.AsType[*installationReachError](err)
	if !ok || h.principals == nil {
		return false
	}

	h.appendServerChangeReason(r, p, serverChange{
		at: h.principals.Now(), action: refusal.denied.Action,
		object: principal.Ref(r.PathValue("id")), outcome: audit.OutcomeDenied,
	}, refusal.reason)

	return true
}

// listGroupsOfPrincipal serves GET /api/server/principals/{id}/groups: one
// page, ordered by name, with the protected flag of each group.
func (h *Handler) listGroupsOfPrincipal(
	_ http.ResponseWriter, r *http.Request, svc *principal.Service, _ audit.Entry, caller identity.Principal,
) (principalResult, error) {
	target, err := svc.GetPrincipal(r.Context(), r.PathValue("id"))
	if err != nil {
		return failed(""), err
	}

	err = h.refuseInstallationReach(r.Context(), caller, identity.ActionServerReadPrincipals, target)
	if err != nil {
		return failed(""), err
	}

	req, err := pageRequest(r)
	if err != nil {
		return failed(""), err
	}

	page, err := svc.ListGroupsOf(r.Context(), r.PathValue("id"), req)
	if err != nil {
		return failed(""), err
	}

	body, err := h.protectedGroupsOf(r.Context(), caller, page)
	if err != nil {
		return failed(""), err
	}

	return ok(http.StatusOK, body, ""), nil
}

// createGroup serves POST /api/server/groups: it answers 201 with the new
// group. A name that another group holds without regard to case answers 409.
func (h *Handler) createGroup(
	w http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, caller identity.Principal,
) (principalResult, error) {
	var req createGroupRequest
	if err := decodeStrict(w, r, &req, errGroupBody); err != nil {
		return failed("groups"), err
	}

	if req.Name == nil {
		return failed("groups"), errGroupBody
	}

	if hidden := refuseHiddenPtr("description", req.Description); hidden != nil {
		return failed("groups"), hidden
	}

	in := principal.GroupInput{Name: *req.Name, Description: ""}
	if req.Description != nil {
		in.Description = *req.Description
	}

	g, err := svc.CreateGroup(r.Context(), e, in)
	if err != nil {
		return failed("groups"), err
	}

	return ok(http.StatusCreated, h.storedGroupOf(r.Context(), caller, g), principal.GroupRef(g.ID)), nil
}

// listGroups serves GET /api/server/groups: one page, ordered by name, with
// the protected flag of each group.
func (h *Handler) listGroups(
	_ http.ResponseWriter, r *http.Request, svc *principal.Service, _ audit.Entry, caller identity.Principal,
) (principalResult, error) {
	req, err := pageRequest(r)
	if err != nil {
		return failed(""), err
	}

	page, err := svc.ListGroups(r.Context(), req)
	if err != nil {
		return failed(""), err
	}

	body, err := h.protectedGroupsOf(r.Context(), caller, page)
	if err != nil {
		return failed(""), err
	}

	return ok(http.StatusOK, body, ""), nil
}

// getGroup serves GET /api/server/groups/{id}. An unknown ID answers 404.
// The group carries its protected flag.
func (h *Handler) getGroup(
	_ http.ResponseWriter, r *http.Request, svc *principal.Service, _ audit.Entry, caller identity.Principal,
) (principalResult, error) {
	g, err := svc.GetGroup(r.Context(), r.PathValue("id"))
	if err != nil {
		return failed(""), err
	}

	body, err := h.protectedGroupOf(r.Context(), caller, g)
	if err != nil {
		return failed(""), err
	}

	return ok(http.StatusOK, body, ""), nil
}

// changeGroup serves PATCH /api/server/groups/{id}: it renames the group,
// changes its description, closes or opens it to the identity provider, or
// combines those, and answers 200 with the stored group and its protected
// flag.
func (h *Handler) changeGroup(
	w http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, caller identity.Principal,
) (principalResult, error) {
	var req changeGroupRequest

	object := principal.GroupRef(r.PathValue("id"))
	empty := func() bool {
		return req.Name == nil && req.Description == nil && req.ClosedToIdentityProvider == nil
	}

	err := decodeChange(w, r, &req, errGroupChangeBody, empty)
	if err != nil {
		return failed(object), err
	}

	if hidden := refuseHiddenPtr("description", req.Description); hidden != nil {
		return failed(object), hidden
	}

	ctx := h.withFreshness(r.Context())

	if req.ClosedToIdentityProvider != nil && !*req.ClosedToIdentityProvider {
		// Defense in depth: the principal service asks for the same step before
		// it opens a group; this check stays so that a stale session gets the
		// code that asks for a new sign-in, and it does not rely on the service.
		if stale := requireFresh(r.WithContext(ctx)); stale != nil {
			return failed(object), stale
		}
	}

	g, err := svc.UpdateGroup(ctx, e, caller, r.PathValue("id"), principal.GroupUpdate{
		Name:                     req.Name,
		Description:              req.Description,
		ClosedToIdentityProvider: req.ClosedToIdentityProvider,
	})
	if err != nil {
		return failed(object), err
	}

	return ok(http.StatusOK, h.storedGroupOf(r.Context(), caller, g), object), nil
}

// deleteGroup serves DELETE /api/server/groups/{id}: it ends the group and
// its memberships, and answers 204. The members keep their records.
func deleteGroup(
	_ http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, caller identity.Principal,
) (principalResult, error) {
	object := principal.GroupRef(r.PathValue("id"))

	if err := svc.DeleteGroup(r.Context(), e, caller, r.PathValue("id")); err != nil {
		return failed(object), err
	}

	return ok(http.StatusNoContent, nil, object), nil
}

// listMembers serves GET /api/server/groups/{id}/members: one page, ordered
// by subject.
func listMembers(
	_ http.ResponseWriter, r *http.Request, svc *principal.Service, _ audit.Entry, _ identity.Principal,
) (principalResult, error) {
	req, err := pageRequest(r)
	if err != nil {
		return failed(""), err
	}

	page, err := svc.ListMembers(r.Context(), r.PathValue("id"), req)
	if err != nil {
		return failed(""), err
	}

	out := memberListResponse{
		Members: make([]memberResponse, 0, len(page.Items)), NextCursor: page.NextCursor, Total: page.Total,
	}
	for i := range page.Items {
		out.Members = append(out.Members, memberResponse{
			AddedAt:   wireTime(page.Items[i].AddedAt),
			Principal: principalOf(page.Items[i].Principal),
		})
	}

	return ok(http.StatusOK, out, ""), nil
}

// addMember serves POST /api/server/groups/{id}/members: it puts the
// principal of the body in the group and answers 201 with the member. A
// principal that is a member answers 409, and so does a rejoin in the same
// millisecond as a removal: the message says to try again. An unknown group
// or principal answers 404. A housekeeping principal answers 400 with the
// code principal.reserved-subject.
func addMember(
	w http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, caller identity.Principal,
) (principalResult, error) {
	var req addMemberRequest
	if err := decodeStrict(w, r, &req, errMemberBody); err != nil {
		return failed(principal.GroupRef(r.PathValue("id"))), err
	}

	if req.PrincipalID == nil || *req.PrincipalID == "" {
		return failed(principal.GroupRef(r.PathValue("id"))), errMemberBody
	}

	ctx := r.Context()
	object := principal.MemberRef(r.PathValue("id"), *req.PrincipalID)

	// Defense in depth: the principal service and the store refuse a
	// housekeeping principal too. This check stays so that the route refuses
	// it before any read. Each housekeeping record has the ID prefix, and no
	// record can take a housekeeping subject, so the route checks the ID of
	// the request. The error wraps ErrReservedSubject, so the route writes
	// the denied entry of this refusal.
	if err := principal.RefuseHousekeepingMember(*req.PrincipalID, ""); err != nil {
		return failed(object), err
	}

	p, err := svc.GetPrincipal(ctx, *req.PrincipalID)
	if err != nil {
		return failed(object), err
	}

	m, err := svc.AddMember(ctx, e, caller, r.PathValue("id"), p.ID)
	if err != nil {
		return failed(object), err
	}

	return ok(http.StatusCreated, memberResponse{AddedAt: wireTime(m.AddedAt), Principal: principalOf(p)}, object), nil
}

// removeMember serves DELETE /api/server/groups/{id}/members/{principal}:
// it ends the membership and answers 204. The principal keeps its record.
func removeMember(
	_ http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, caller identity.Principal,
) (principalResult, error) {
	object := principal.MemberRef(r.PathValue("id"), r.PathValue("principal"))

	if err := svc.RemoveMember(r.Context(), e, caller, r.PathValue("id"), r.PathValue("principal")); err != nil {
		return failed(object), err
	}

	return ok(http.StatusNoContent, nil, object), nil
}

// classifyPrincipal maps the principal and group errors of a bad request and
// of the break-glass rules to their status and message: a bad body, subject,
// name or kind answers 400, and a break-glass rule 400, 403 or 409. It runs
// before classifyIdentity, so a role or token error that also wraps one of
// these errors keeps this answer. The errors of the state of a principal
// map in classifyPrincipalState, after classifyIdentity. The domain wraps
// each sentinel with the ID or the name it acted on, never with driver text.
func classifyPrincipal(err error) (failure, bool) {
	if f, ok := classifyPrincipalRequest(err); ok {
		return f, true
	}

	return classifyBreakGlass(err)
}

// breakGlassPasswordMessage is the answer of a write that would give a
// break-glass account a local password.
const breakGlassPasswordMessage = "A break-glass account must have no local password. " +
	"Remove the password first. See the break-glass accounts guide."

// classifyBreakGlass maps the errors of the break-glass rules: a change that
// leaves too few working break-glass accounts and a break-glass account with
// a local password answer 409, a break-glass account that is not a person
// 400, and a verdict of a person of the break-glass use on its own review
// 403.
func classifyBreakGlass(err error) (failure, bool) {
	switch {
	case errors.Is(err, principal.ErrNoWorkingBreakGlass):
		return failCoded(http.StatusConflict, noWorkingBreakGlassMessage, errcode.PrincipalNoWorkingBreakGlass), true
	case errors.Is(err, principal.ErrBreakGlassPassword):
		return failCoded(http.StatusConflict, breakGlassPasswordMessage, errcode.PrincipalBreakGlassPassword), true
	case errors.Is(err, principal.ErrBreakGlassKind):
		return failCoded(
			http.StatusBadRequest,
			principal.ErrBreakGlassKind.Error(),
			errcode.PrincipalBreakGlassKind,
		), true
	case errors.Is(err, errBreakGlassBody):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.RequestBodyInvalid), true
	case errors.Is(err, breakglass.ErrSelfReview):
		return failCoded(http.StatusForbidden, breakglass.ErrSelfReview.Error(), errcode.BreakGlassSelfReview), true
	}

	return fail(0, ""), false
}

// classifyPrincipalRequest maps the errors of a bad body, subject, page or
// size to 400 and 413. The agent errors map before ErrInvalid and
// ErrReservedSubject, which they also wrap.
func classifyPrincipalRequest(err error) (failure, bool) {
	switch {
	case errors.Is(err, errPrincipalBody), errors.Is(err, errPrincipalChangeBody),
		errors.Is(err, errGroupBody), errors.Is(err, errGroupChangeBody), errors.Is(err, errMemberBody),
		errors.Is(err, errNamespacePrincipalBody), errors.Is(err, errGroupTrustBody):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.RequestBodyInvalid), true
	case errors.Is(err, principal.ErrAgentSponsorInvalid):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.AgentSponsorInvalid), true
	case errors.Is(err, principal.ErrAgentSubjectReserved):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.AgentSubjectReserved), true
	case errors.Is(err, principal.ErrInvalid):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.PrincipalInvalid), true
	case errors.Is(err, principal.ErrReservedSubject):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.PrincipalReservedSubject), true
	case errors.Is(err, errPageQuery):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.RequestPageSizeInvalid), true
	}

	return fail(0, ""), false
}

// classifyPrincipalState maps the errors of a taken, disabled, kept or unknown
// principal, and of a store with no principal port: a taken subject, name or
// membership answers 409, an unknown principal, group or membership 404, and
// a store with no principal port 501. A membership change of a group that a
// directory keeps answers 409, and the message names the directory. It runs
// after classifyIdentity: the end of the last site administrator maps there,
// in classifyAccess.
func classifyPrincipalState(err error) (failure, bool) {
	switch {
	case errors.Is(err, principal.ErrAlreadyExists):
		return failCoded(http.StatusConflict, err.Error(), errcode.PrincipalAlreadyExists), true
	case errors.Is(err, principal.ErrManagedByDirectory):
		return failCoded(http.StatusConflict, err.Error(), errcode.PrincipalManagedByDirectory), true
	case errors.Is(err, principal.ErrNotDisabled):
		return failCoded(http.StatusConflict, err.Error(), errcode.PrincipalNotDisabled), true
	case errors.Is(err, principal.ErrDisabled):
		return failCoded(http.StatusConflict, err.Error(), errcode.PrincipalDisabled), true
	case errors.Is(err, principal.ErrNotFound):
		return failCoded(http.StatusNotFound, err.Error(), errcode.PrincipalNotFound), true
	case errors.Is(err, errNoPrincipalStore), errors.Is(err, principal.ErrNoGroupTrust):
		return failCoded(http.StatusNotImplemented, err.Error(), errcode.PrincipalUnsupported), true
	}

	return fail(0, ""), false
}

var errStoredDisableKind = errors.New("the stored principal kind is invalid")

func disableFailureCode(err error) string {
	switch {
	case errors.Is(err, principal.ErrBreakGlassNoticeFailed):
		return errcode.PrincipalBreakGlassNoticeFailed
	case errors.Is(err, principal.ErrBreakGlassNoticeUnavailable):
		return errcode.PrincipalBreakGlassNoticeUnavailable
	case errors.Is(err, principal.ErrBreakGlassNeedsNotice),
		errors.Is(err, principal.ErrNotBreakGlass),
		errors.Is(err, principal.ErrBreakGlassActorRefused):
		return errcode.PrincipalBreakGlassNoticeRefused
	case errors.Is(err, errStoredDisableKind):
		return errcode.PrincipalInvalid
	default:
		return ""
	}
}

func classifyDisable(err error) (failure, bool) {
	if code := disableFailureCode(err); code != "" {
		return failCoded(
			http.StatusInternalServerError,
			"The server could not change the break-glass account.",
			code,
		), true
	}
	return fail(0, ""), false
}
