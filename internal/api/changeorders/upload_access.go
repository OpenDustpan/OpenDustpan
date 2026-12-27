package changeorders

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const (
	uploadTool      = "opentofu"
	maxUploadUnitID = 100
	// uploadAuditTimeout limits the write of the entry of a refusal.
	uploadAuditTimeout = 5 * time.Second
)

// UploadAccess checks the caller and the target before the first body or state read.
type UploadAccess struct {
	Addresses  route.AddressChecker
	Tokens     identity.Authenticator
	Grants     identity.Authorizer
	People     changeordersvc.People
	Namespaces *namespace.Service
	Units      interface {
		UnitObjects(ctx context.Context, ids []string) (map[string]identity.Object, error)
		GetWorkspaceByID(ctx context.Context, id workspace.ID) (workspace.Workspace, error)
	}
	Audit interface {
		Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
		AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
	}
	Now    func() time.Time
	Logger *slog.Logger
}

// UploadTarget identifies the author and the live unit at the time of the check.
// A later write must check the authority and the owner again.
type UploadTarget struct {
	Actor     changeorder.Actor
	Namespace namespace.Namespace
	Unit      identity.Object
}

// Check verifies access before it validates the required key. It neither
// reserves the key nor reads the body. The caller must stop on false.
func (a UploadAccess) Check(w http.ResponseWriter, r *http.Request) (UploadTarget, idempotency.Key, bool) {
	var empty UploadTarget
	ctx := r.Context()
	wr := problem.Writer{Logger: a.Logger, KeepDenied: nil, Classify: classify}
	var guard route.Guard
	guard.Tokens = a.Tokens
	if len(apidesc.HeaderValues(r, "Authorization")) != 1 ||
		!strings.HasPrefix(apidesc.Header(r, "Authorization"), "Bearer ") {
		wr.Write(ctx, w, identity.ErrUnauthenticated)
		return empty, "", false
	}
	p, _, err := guard.Authenticate(r)
	if err != nil {
		if errors.Is(err, identity.ErrUnauthenticated) {
			wr.Write(ctx, w, err)
		} else {
			wr.WriteProblem(ctx, w, a.failure(ctx, "upload.authenticate", err))
		}
		return empty, "", false
	}
	if p.Subject == "" {
		wr.Write(ctx, w, identity.ErrUnauthenticated)
		return empty, "", false
	}
	var target UploadTarget
	refusal := a.checkTarget(ctx, p, r, &target)
	if refusal.Status == 0 {
		var key idempotency.Key
		key, refusal = uploadKey(r)
		if refusal.Status == 0 {
			return target, key, true
		}
	}
	if err := a.recordRefusal(r, p, target, refusal); err != nil {
		refusal = a.failure(ctx, "upload.audit", err)
	}
	wr.WriteProblem(ctx, w, refusal)
	return empty, "", false
}

func uploadKey(r *http.Request) (idempotency.Key, problem.Problem) {
	values := apidesc.HeaderValues(r, idempotent.Header)
	if len(values) == 0 {
		return "", problem.New(http.StatusBadRequest, idempotent.CodeRequired, "Send Idempotency-Key.")
	}
	if len(values) == 1 {
		if key, err := idempotency.ParseKey(values[0]); err == nil {
			var allowed problem.Problem
			return key, allowed
		}
	}
	return "", problem.New(http.StatusBadRequest, idempotent.CodeInvalidKey, "Send one valid Idempotency-Key.")
}

func (a UploadAccess) checkTarget(
	ctx context.Context,
	p identity.Principal,
	r *http.Request,
	t *UploadTarget,
) problem.Problem {
	id := r.PathValue("unit_id")
	if !strings.HasPrefix(id, "ws-") || len(id) == 3 || !ident.Valid(id, maxUploadUnitID) {
		return hiddenUnit()
	}
	name, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return hiddenUnit()
	}
	if refusal := a.checkUploader(ctx, p, name, t); refusal.Status != 0 {
		return refusal
	}
	if refusal := a.checkUploadNamespace(ctx, p, name, t); refusal.Status != 0 {
		return refusal
	}
	if refusal := a.checkUnit(ctx, p, id, t); refusal.Status != 0 {
		return refusal
	}
	if err = a.Grants.Authorize(ctx, p, identity.ActionChangeOrderAuthor, t.Unit); err != nil {
		return a.refuse(ctx, "upload.author-grant", err, identity.ErrDenied, uploadForbidden())
	}
	if err = a.Grants.Authorize(ctx, p, identity.ActionUnitRunPlan, t.Unit); err != nil {
		needed := problem.New(http.StatusForbidden, errcode.UploadPlanRequired,
			"unit:run-plan needed on the unit. Ask a namespace administrator for the grant.")
		return a.refuse(ctx, "upload.plan-grant", err, identity.ErrDenied, needed)
	}
	var allowed problem.Problem
	return allowed
}

func (a UploadAccess) checkUploader(
	ctx context.Context,
	p identity.Principal,
	name namespace.Name,
	t *UploadTarget,
) problem.Problem {
	if ineligible(p) {
		return uploadForbidden()
	}
	rec, err := a.People.GetPrincipalBySubject(ctx, p.Subject)
	if err != nil {
		return a.refuse(ctx, "upload.principal", err, principal.ErrNotFound, uploadForbidden())
	}
	actor := changeorder.Actor{PrincipalID: rec.ID, Subject: rec.Subject, Kind: identity.Kind(rec.Kind), Agent: ""}
	if !eligibleRecord(rec, name) || !actor.Kind.Known() || actor.Kind == identity.KindWorkload ||
		rec.Subject != p.Subject ||
		(p.Kind != "" && p.Kind != actor.Kind) ||
		actor.CheckAgent(changeorder.MethodCreate) != nil {
		return uploadForbidden()
	}
	t.Actor = actor
	var allowed problem.Problem
	return allowed
}

// ineligible refuses a caller by its claims. It refuses a token from a trust
// rule until the record of an upload can name the rule and the outside subject.
// It refuses a workload by its kind. Defense in depth: the check of the stored
// record refuses the kind too, for a caller with no kind in its claims.
func ineligible(p identity.Principal) bool {
	return !uploadSubject(p) || p.JobID != "" ||
		(p.Credential != "" && p.Credential != identity.CredentialAccessToken) ||
		p.Kind == identity.KindAgent || p.Kind == identity.KindWorkload || (p.Kind != "" && !p.Kind.Known())
}

// Match the subject form for a local person. ValidateSubject reserves
// this prefix even when the subject has the correct form.
var uploadLocalSubject = regexp.MustCompile("^" + principal.LocalSubjectPrefix + "[A-Za-z0-9._@+:/-]{1,249}$")

// A restored record can claim a different kind for a reserved subject.
// Only the local and dev sign-ins can give a person a reserved subject.
func uploadSubject(p identity.Principal) bool {
	if principal.IsLocalSubject(p.Subject) || principal.IsDevSubject(p.Subject) {
		return (p.Kind == "" || p.Kind == identity.KindPerson) &&
			(p.Subject == principal.DemoSubject || p.Subject == principal.DevAdminSubject ||
				uploadLocalSubject.MatchString(p.Subject))
	}
	if principal.IsNamespaceSubject(p.Subject) {
		id, exact := strings.CutPrefix(p.Subject, principal.NamespaceSubjectPrefix)

		return exact && principal.ValidID(id) && (p.Kind == "" || p.Kind == identity.KindService)
	}
	return principal.ValidateSubject(p.Subject) == nil
}

func eligibleRecord(rec principal.Principal, name namespace.Name) bool {
	if !principal.ValidID(rec.ID) || !rec.DisabledAt.IsZero() ||
		principal.RefuseHousekeepingCredential(rec.ID, rec.Subject, rec.Source) != nil {
		return false
	}
	if principal.IsLocalSubject(rec.Subject) || principal.IsDevSubject(rec.Subject) {
		if rec.Kind != principal.KindPerson || rec.Source != principal.SourceLocal {
			return false
		}
	}
	// Defense in depth: the store refuses a subject that does not agree with the
	// ID and the home of its principal. This check stays so that a damaged row
	// uploads nothing.
	if principal.CheckNamespaceSubject(rec) != nil {
		return false
	}
	return rec.Namespace == "" || (rec.Kind == principal.KindService && rec.Namespace == name)
}

func (a UploadAccess) checkUploadNamespace(
	ctx context.Context,
	p identity.Principal,
	name namespace.Name,
	t *UploadTarget,
) problem.Problem {
	if err := a.Addresses.CheckAddress(ctx, name); err != nil {
		return a.refuse(ctx, "upload.address", err, ipallow.ErrAddressNotAllowed, uploadForbidden())
	}
	if err := a.Grants.Authorize(ctx, p, identity.ActionNamespaceRead, identity.NamespaceObject(name)); err != nil {
		return a.refuse(ctx, "upload.namespace-grant", err, identity.ErrDenied, hiddenUnit())
	}
	ns, err := a.Namespaces.Get(ctx, name)
	if err != nil {
		return a.refuse(ctx, "upload.namespace", err, namespace.ErrNotFound, hiddenUnit())
	}
	if _, err = namespace.ParseID(ns.ID.String()); err != nil || ns.Name != name || ns.FailoverVersion <= 0 {
		return hiddenUnit()
	}
	t.Namespace = ns
	var allowed problem.Problem
	return allowed
}

func (a UploadAccess) checkUnit(ctx context.Context, p identity.Principal, id string, t *UploadTarget) problem.Problem {
	scope, err := a.Grants.ListObjects(ctx, p, identity.ActionChangeOrderRead)
	if err != nil {
		return a.refuse(ctx, "upload.read-scope", err, identity.ErrDenied, hiddenUnit())
	}
	if !mayReadUnit(scope, t.Namespace.Name, id) {
		return hiddenUnit()
	}
	return a.checkLiveUnit(ctx, p, id, t)
}

func (a UploadAccess) checkLiveUnit(
	ctx context.Context,
	p identity.Principal,
	id string,
	t *UploadTarget,
) problem.Problem {
	units, err := a.Units.UnitObjects(ctx, []string{id})
	if err != nil {
		return a.failure(ctx, "upload.unit", err)
	}
	obj := units[id]
	// Defense in depth: an object with this unit ID is a unit. The kind check
	// does not rely on that.
	if !obj.IsUnit() || obj.UnitID() != id || obj.Tool() != uploadTool || obj.Namespace() != t.Namespace.Name {
		return hiddenUnit()
	}
	if err = a.Grants.Authorize(ctx, p, identity.ActionChangeOrderRead, obj); err != nil {
		return a.refuse(ctx, "upload.read-grant", err, identity.ErrDenied, hiddenUnit())
	}
	ws, err := a.Units.GetWorkspaceByID(ctx, workspace.ID(id))
	if err != nil {
		return a.refuse(ctx, "upload.workspace", err, workspace.ErrNotFound, hiddenUnit())
	}
	// Defense in depth: A restored workspace can have the same name and a different owner.
	if !matchesOwner(ws, id, t.Namespace, obj) {
		return hiddenUnit()
	}
	t.Unit = obj
	var allowed problem.Problem
	return allowed
}

func matchesOwner(ws workspace.Workspace, id string, ns namespace.Namespace, obj identity.Object) bool {
	// Defense in depth: the store checks a name when it makes the workspace. A
	// restored row did not pass that check.
	_, err := workspace.ParseName(ws.Ref.Name.String())
	return err == nil && ws.ID.String() == id &&
		ws.NamespaceID == ns.ID && ws.Ref.Namespace == ns.Name && ws.Ref.Name.String() == obj.UnitName()
}

// A collection grant needs the exact unit check. A direct grant already identifies the unit.
func mayReadUnit(scope identity.Scope, name namespace.Name, id string) bool {
	if scope.Contains(identity.NamespaceObject(name)) {
		return true
	}
	for i := range scope.Collections {
		c := &scope.Collections[i]
		if c.Namespace() == name {
			return true
		}
	}
	for i := range scope.Units {
		u := &scope.Units[i]
		if u.Namespace() == name && u.Tool() == uploadTool && u.UnitID() == id {
			return true
		}
	}
	return false
}

// recordRefusal outlives the request: a client that disconnects must not lose
// the entry of its refusal.
func (a UploadAccess) recordRefusal(
	r *http.Request,
	p identity.Principal,
	t UploadTarget,
	refusal problem.Problem,
) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), uploadAuditTimeout)
	defer cancel()
	var e audit.Entry
	facts := requestfacts.Read(r, audit.ChannelAPI)
	e.SourceIP, e.UserAgent, e.RequestID = facts.SourceIP(), facts.UserAgent(), requestid.FromContext(ctx)
	e.At, e.Subject, e.TokenID, e.JobID = a.Now(), p.Subject, p.TokenID, p.JobID
	if p.Kind.Known() {
		e.PrincipalKind = string(p.Kind)
	}
	e.Channel, e.Kind, e.Action, e.Reason = audit.ChannelAPI, audit.KindChange, "plan.upload", refusal.Code
	e.Outcome = audit.OutcomeDenied
	if refusal.Status == http.StatusServiceUnavailable {
		e.Outcome = audit.OutcomeFailure
	}
	if t.Namespace.ID == "" {
		e.Namespace, e.Object = audit.ServerScope, identity.ServerObject().String()
		_, err := a.Audit.AppendServer(ctx, e)
		return err
	}
	e.Namespace, e.Object = t.Namespace.Name, identity.NamespaceObject(t.Namespace.Name).String()
	if t.Unit.IsUnit() {
		e.Object, e.ObjectID = t.Unit.String(), t.Unit.UnitID()
	}
	_, err := a.Audit.Append(ctx, t.Namespace.Fence(), e)
	return err
}

// refuse returns refusal for the expected error, and a failure for any other.
func (a UploadAccess) refuse(
	ctx context.Context, step string, err, expected error, refusal problem.Problem,
) problem.Problem {
	if errors.Is(err, expected) {
		return refusal
	}
	return a.failure(ctx, step, err)
}

// failure logs the step and the class of the cause, never the error text. The
// answer names neither.
func (a UploadAccess) failure(ctx context.Context, step string, err error) problem.Problem {
	faultlog.LogServer(ctx, a.Logger, "the access check of an upload could not complete", faultlog.Fields{
		Status: http.StatusServiceUnavailable, Cause: faultlog.Cause(err),
		Code: errcode.UploadUnavailableService, Op: step,
	})
	return problem.New(http.StatusServiceUnavailable, errcode.UploadUnavailableService, "Retry with the same key.")
}

func hiddenUnit() problem.Problem {
	return problem.New(http.StatusNotFound, errcode.UploadUnavailable, "Unit unavailable.")
}

func uploadForbidden() problem.Problem {
	return problem.New(http.StatusForbidden, errcode.UploadForbidden, "Upload forbidden.")
}
