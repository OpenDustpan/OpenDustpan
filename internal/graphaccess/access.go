// Package graphaccess filters graph reads for one caller.
package graphaccess

import (
	"context"
	"errors"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Reader checks graph access for one caller.
type Reader struct {
	authz       identity.Authorizer
	collections access.CollectionUnits
	store       access.ReviewStore
	entries     audit.ServerStore
	caller      identity.Principal
	now         func() time.Time
}

// Ports holds the ports of a Reader.
type Ports struct {
	// Authorizer lists the read scope of the caller.
	Authorizer identity.Authorizer
	// Collections lists the units of a collection.
	Collections access.CollectionUnits
	// Store reads the stable identity of units.
	Store access.ReviewStore
	// Audit records each refusal that a failed lookup causes.
	Audit audit.ServerStore
	// Now gives the time of an audit entry. Nil means time.Now.
	Now func() time.Time
}

// New returns a graph access reader for caller that gets the current grants
// for each batch.
func New(ports Ports, caller identity.Principal) Reader {
	now := ports.Now
	if now == nil {
		now = time.Now
	}

	return Reader{
		authz: ports.Authorizer, collections: ports.Collections, store: ports.Store, entries: ports.Audit,
		caller: caller, now: now,
	}
}

// Keep object names and IDs from lookup errors out of graph results.
var (
	errRead = errors.New("cannot determine graph read access")
	// errUnrecorded is the error of a refusal that the audit log did not
	// record.
	errUnrecorded = errors.New("cannot determine graph read access, and cannot record the refusal")
)

// The fields of the audit entry of a refusal. A reason names the lookup that
// failed. It holds no name, ID or error text of a lookup.
const (
	// AuditObject is the object of the audit entry of a refusal.
	AuditObject = "graph"
	// ReasonScope is the reason when the authorizer cannot list the read
	// scope of the caller.
	ReasonScope = "graph read refused: the read scope of the caller cannot be read"
	// ReasonMembers is the reason when the units of a collection cannot be
	// read.
	ReasonMembers = "graph read refused: the units of a collection cannot be read"
	// ReasonReview is the reason when the stable identity of the units of
	// the batch cannot be read.
	ReasonReview = "graph read refused: the units of the batch cannot be read"
	// ReasonLimits is the reason when the access limits of a unit of the batch
	// cannot be read.
	ReasonLimits = "graph read refused: the access limits of the units cannot be read"
	// ReasonNoReadPorts is the reason when the reader has no authorizer,
	// collection port or review store.
	ReasonNoReadPorts = "graph read refused: the server has no access port"
	// auditTimeout bounds the write of the entry of a refusal.
	auditTimeout = 5 * time.Second
)

// Readable returns only the requested units that the caller can read.
func (r Reader) Readable(ctx context.Context, units []graph.Unit) (map[graph.Unit]bool, error) {
	if len(units) > graph.MaxBatch {
		return nil, graph.ErrInvalidQuery
	}

	for _, u := range units {
		if u.Validate() != nil {
			return nil, graph.ErrInvalidUnit
		}
	}

	if r.authz == nil {
		return nil, r.refuse(ctx, ReasonNoReadPorts)
	}

	scope, err := r.authz.ListObjects(ctx, r.caller, identity.ActionUnitRead)
	if err != nil {
		return nil, r.refuse(ctx, ReasonScope)
	}

	allowed, pending := partition(scope, units)
	if err := r.addMembers(ctx, scope, pending, units, allowed); err != nil {
		return nil, err
	}

	if err := r.dropLimited(ctx, allowed); err != nil {
		return nil, err
	}

	return allowed, nil
}

// dropLimited removes from allowed each unit whose read an access limit refuses. The
// scope of the authorizer holds what the grants give. A unit whose stable identity the
// store does not confirm goes too, because the limits then cannot be asked for it.
func (r Reader) dropLimited(ctx context.Context, allowed map[graph.Unit]bool) error {
	if len(allowed) == 0 || !gate.LimitsExist(ctx, r.authz) {
		return nil
	}

	if r.store == nil {
		return r.refuse(ctx, ReasonNoReadPorts)
	}

	refs := make([]access.UnitRef, 0, len(allowed))
	for u := range allowed {
		refs = append(refs, access.UnitRef{Namespace: u.Namespace, ID: u.ID})
	}

	states, err := r.store.ReviewUnits(ctx, refs)
	if err != nil {
		return r.refuse(ctx, ReasonReview)
	}

	for u := range allowed {
		obj := states[access.UnitRef{Namespace: u.Namespace, ID: u.ID}].Object
		if !isUnit(obj, u) {
			delete(allowed, u)

			continue
		}

		err := gate.ProbeLimits(ctx, r.authz, r.caller, identity.ActionUnitRead, obj)

		switch {
		case errors.Is(err, identity.ErrDenied):
			delete(allowed, u)
		case err != nil:
			return r.refuse(ctx, ReasonLimits)
		default:
		}
	}

	return nil
}

// isUnit reports whether obj is the unit u, by its full identity.
func isUnit(obj identity.Object, u graph.Unit) bool {
	return obj.IsUnit() && obj.Namespace() == u.Namespace && obj.UnitID() == u.ID && obj.Tool() == u.Tool
}

// refuse writes one denied audit entry with reason and returns the error of
// the refusal. The read fails closed also when the entry cannot be written.
func (r Reader) refuse(ctx context.Context, reason string) error {
	if r.entries == nil {
		return errUnrecorded
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()

	p := r.caller
	entry := audit.Entry{
		At:            r.now().UTC(),
		Namespace:     audit.ServerScope,
		Subject:       p.Subject,
		IDPSubject:    "",
		TokenID:       p.TokenID,
		Action:        string(identity.ActionUnitRead),
		Object:        AuditObject,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelFrom(ctx),
		Kind:          audit.KindSecurity,
		Outcome:       audit.OutcomeDenied,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: string(p.Kind),
		JobID:         p.JobID,
		Reason:        reason,
		Origin:        nil,
	}

	if _, err := r.entries.AppendServer(ctx, entry); err != nil {
		return errUnrecorded
	}

	return errRead
}

// A key is a requested ID without a direct grant. Its value is true only
// after an authorized collection lists that ID in the same namespace.
type candidates map[namespace.Name]map[string]bool

func partition(scope identity.Scope, units []graph.Unit) (map[graph.Unit]bool, candidates) {
	explicit := make(map[graph.Unit]bool)
	for i := range scope.Units {
		obj := scope.Units[i]
		// Defense in depth: do not rely on the authorizer to remove
		// explicit grants in namespaces that the scope excludes.
		if obj.IsUnit() && obj.UnitID() != "" && scope.Contains(obj) {
			explicit[graph.Unit{Namespace: obj.Namespace(), Tool: obj.Tool(), ID: obj.UnitID()}] = true
		}
	}

	allowed := make(map[graph.Unit]bool)
	pending := make(candidates)

	for _, u := range units {
		if scope.Contains(identity.NamespaceObject(u.Namespace)) || explicit[u] {
			allowed[u] = true
			continue
		}

		if pending[u.Namespace] == nil {
			pending[u.Namespace] = make(map[string]bool)
		}

		pending[u.Namespace][u.ID] = false
	}

	return allowed, pending
}

func (r Reader) members(ctx context.Context, scope identity.Scope, pending candidates) ([]access.UnitRef, error) {
	var refs []access.UnitRef

	for i := range scope.Collections {
		col := scope.Collections[i]
		wanted := pending[col.Namespace()]
		// Defense in depth: an excluded collection must never cause a
		// membership read, even if the authorizer returns its grant.
		if len(wanted) == 0 || !col.IsCollection() || col.CollectionID() == "" || !scope.Contains(col) {
			continue
		}

		if r.collections == nil || r.store == nil {
			return nil, r.refuse(ctx, ReasonNoReadPorts)
		}

		ids, err := r.collections.CollectionUnitIDs(ctx, col)
		if err != nil {
			return nil, r.refuse(ctx, ReasonMembers)
		}

		for _, id := range ids {
			if found, requested := wanted[id]; requested && !found {
				wanted[id] = true
				refs = append(refs, access.UnitRef{Namespace: col.Namespace(), ID: id})
			}
		}
	}

	return refs, nil
}

func (r Reader) addMembers(
	ctx context.Context,
	scope identity.Scope,
	pending candidates,
	units []graph.Unit,
	allowed map[graph.Unit]bool,
) error {
	refs, err := r.members(ctx, scope, pending)
	if err != nil || len(refs) == 0 {
		return err
	}

	states, err := r.store.ReviewUnits(ctx, refs)
	if err != nil {
		return r.refuse(ctx, ReasonReview)
	}

	for _, u := range units {
		if !pending[u.Namespace][u.ID] {
			continue
		}

		obj := states[access.UnitRef{Namespace: u.Namespace, ID: u.ID}].Object
		// Defense in depth: membership gives only IDs. Check the full
		// identity independently of the store's namespace filter and map key.
		if isUnit(obj, u) {
			allowed[u] = true
		}
	}

	return nil
}
