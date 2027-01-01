package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/gate/limitgroups"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// gateService is the service that checks the writes of state. The alias keeps
// the name of the package out of the files that name gate for the body gate.
type gateService = gate.Service

// reasonNoGateStore is the reason of the effective value "state.write gates:
// off". It is the only case where the gates are off.
const reasonNoGateStore = "the namespace store keeps no gates: it does not implement gate.Store"

// errGateParts means that the store keeps gates and the server lacks a part
// that the gate service needs. The server does not start: it never runs with
// a store that keeps gates and no check of them.
var errGateParts = errors.New("the namespace store keeps gates, so the gate service needs the inventory reader, " +
	"the namespace service and the principal store")

// stateWriteGates is the rule of the state.write gates of a server, which the
// tool adapters and the claimer of the runner protocol share: a store that
// keeps gates gives the gate service, and a store that keeps no gates gives
// the explicit guard of stategate.Off with its reason. A store that keeps
// gates with a part missing stops the start.
type stateWriteGates struct {
	// svc is the gate service. It is nil only when the gates are off.
	svc *gate.Service
	// guard is svc, or the guard of stategate.Off. It is never nil.
	guard stategate.Guard
}

// effective returns the effective value of the state.write gates.
func (g stateWriteGates) effective() stategate.Effective {
	return stategate.EffectiveOf(g.guard)
}

// accessLimitGroups returns the reader through which the guard of a group
// reads the access limits of every scope, or nil when the store keeps none.
// An access limit of a scope that names a group holds for the members of
// that group, so a change of its members that can lift the limit needs a
// site administrator.
func accessLimitGroups(cfg *settings, groups access.Directory) *limitgroups.Reader {
	store, ok := cfg.namespaceStore.(gate.Store)
	if !ok {
		return nil
	}

	return limitgroups.New(store, groups)
}

// newStateWriteGates returns the state.write gates of the server: the gate
// service when the store keeps gates, and the guard of stategate.Off when it
// keeps none. Both SQL adapters keep gates. A store that keeps gates on a
// server with no inventory reader, no namespace service or no principal store
// is an error, so the server does not start: it fails closed.
//
// The gate service checks the grants of authz when a write uses a break-glass
// pass. Give the authorizer chain without the access limits: the gate service
// adds them.
func newStateWriteGates(
	cfg *settings, namespaces *namespace.Service, authz identity.Authorizer,
) (stateWriteGates, error) {
	none := stateWriteGates{svc: nil, guard: nil}

	store, ok := cfg.namespaceStore.(gate.Store)
	if !ok {
		return stateWriteGates{svc: nil, guard: stategate.Off(reasonNoGateStore)}, nil
	}

	parts, err := gateServiceParts(cfg, namespaces, store, authz)
	if err != nil {
		return none, err
	}

	svc, err := gate.NewService(parts)
	if err != nil {
		return none, fmt.Errorf("gate service: %w", err)
	}

	return stateWriteGates{svc: svc, guard: svc}, nil
}

// gateServiceParts returns the parts of the gate service of a server whose gates are
// in store.
func gateServiceParts(
	cfg *settings, namespaces *namespace.Service, store gate.Store, authz identity.Authorizer,
) (gate.ServiceConfig, error) {
	var none gate.ServiceConfig

	principals := principalStoreOf(cfg)

	// Defense in depth: the option check refuses a server with no inventory
	// reader, and the namespace service and the principal store are always
	// built before this call. This check stays so that a new path to this call
	// cannot run a store that keeps gates with no gate service. It does not
	// rely on the option check.
	if cfg.inventoryReader == nil || namespaces == nil || principals == nil {
		return none, fmt.Errorf("%w: %w", ErrMissingOption, errGateParts)
	}

	kindReader, err := newGateKindReader(cfg)
	if err != nil {
		return none, err
	}

	// Both SQL adapters keep the break-glass passes. A store that keeps gates
	// and no passes stops the start, so a pass is never refused with no cause
	// that an operator can see.
	passes, ok := store.(gate.BreakGlassStore)
	if !ok {
		return none, fmt.Errorf("%w: %w", ErrMissingOption, errNoPassStore)
	}

	facts := newInventoryFacts(cfg)

	log := cfg.logger
	if log == nil {
		log = slog.Default()
	}

	producers, err := gateProducers(cfg, namespaces)
	if err != nil {
		return none, err
	}

	return gate.ServiceConfig{
		Store: store, Engine: newGateEngine(), Producers: producers,
		Units: facts, Subjects: newJobClaimSubjects(
			cfg.jobStore, principalSubjects{principals: principals},
		).withClock(cfg.now),
		Fences:     namespaceFences{namespaces: namespaces},
		Namespaces: namespaceFences{namespaces: namespaces}.NamespaceNames,
		KindReader: kindReader, IsDev: principal.IsDevSubject, Now: cfg.now, Log: log,
		BreakGlass: passes,
		Authorizer: authz,
	}, nil
}

// limitedAuthority is the last authorizer chain of the server and the gate
// service that it asks for the access limits.
type limitedAuthority struct {
	authz identity.Authorizer
	gates stateWriteGates
}

// limitedChain builds the gate service over the authorizer chain authz, and
// returns the chain with the access limits as its outermost check: each
// authorized call of the server meets the grants first and the limits next. A
// store that keeps no gates keeps no limit, so it gets authz as it is.
func limitedChain(cfg *settings, authz identity.Authorizer) (limitedAuthority, error) {
	none := limitedAuthority{authz: nil, gates: stateWriteGates{svc: nil, guard: nil}}

	if _, ok := cfg.namespaceStore.(gate.Store); !ok {
		return limitedAuthority{
			authz: authz, gates: stateWriteGates{svc: nil, guard: stategate.Off(reasonNoGateStore)},
		}, nil
	}

	namespaces, err := namespace.NewService(
		namespace.Config{Store: cfg.namespaceStore, Now: cfg.now, Installation: cfg.installation},
	)
	if err != nil {
		return none, fmt.Errorf("namespace service of the gates: %w", err)
	}

	gates, err := newStateWriteGates(cfg, namespaces, authz)
	if err != nil {
		return none, err
	}

	return limitedAuthority{authz: gate.LimitedAuthorizer(authz, gates.svc), gates: gates}, nil
}

// limitIdentityServices gives the services that exist before the authorizer
// chain the access limits of gates. Their own authorizer knows the grants alone,
// so a caller whom a limit holds back would pass their checks without it.
func limitIdentityServices(gates stateWriteGates, grants *access.Service, tokens *accesstoken.Service) {
	if gates.svc == nil || grants == nil {
		return
	}

	grants.SetAccessLimits(gates.svc)

	if tokens != nil {
		tokens.SetAuthorizer(gate.LimitedAuthorizer(grants.Authorizer(), gates.svc))
	}
}

// installationKindReader reads the installation kind of a store. The SQL
// adapters implement it.
type installationKindReader interface {
	ReadKind(ctx context.Context) (installation.Kind, error)
}

// gateKindReader gives the gate service the installation kind of the server
// as a string. Package gate does not import package installation.
type gateKindReader struct {
	// kind is the kind of the server, from WithInstallationKind.
	kind installation.Kind
	// stored reads the kind that the database holds. It is nil for a server
	// with no kind store: such a server claims no kind, and its kind is kind.
	stored installationKindReader
}

// newGateKindReader returns the kind reader of the gate service of cfg. A
// server with a kind store that cannot read the kind does not start.
func newGateKindReader(cfg *settings) (gateKindReader, error) {
	r := gateKindReader{kind: cfg.installationKind, stored: nil}

	if cfg.kindStore == nil {
		return r, nil
	}

	stored, ok := cfg.kindStore.(installationKindReader)
	if !ok {
		return r, fmt.Errorf("%w: %w: the installation kind store cannot read the kind", ErrMissingOption, errGateParts)
	}

	r.stored = stored

	return r, nil
}

// ReadKind implements gate.KindReader. It gives the kind of the server, and,
// with a kind store, the kind that the database holds. An error of the store,
// or a stored kind that is not the kind of the server, returns an error, so
// the gate service fails closed.
func (r gateKindReader) ReadKind(ctx context.Context) (string, error) {
	if r.stored == nil {
		return r.kind.String(), nil
	}

	stored, err := r.stored.ReadKind(ctx)
	if err != nil {
		return "", fmt.Errorf("read the installation kind: %w", err)
	}

	// Defense in depth: the start claims the kind and stops on a database of
	// another kind. This check stays so that a database that changed after the
	// start does not get the approver rules of the wrong kind.
	if stored != r.kind {
		return "", &installation.MismatchError{Stored: stored, Want: r.kind}
	}

	return stored.String(), nil
}

// newGateEngine returns the linked policy engine. It knows each action of the
// access families, so an access limit that names an action of the server
// checks, and one that names another action does not.
func newGateEngine() *cedargo.Engine {
	var actions []string
	for _, family := range []access.Family{
		access.FamilyOperator, access.FamilyAdministration, access.FamilyData,
		access.FamilyDelegation, access.FamilySelf,
	} {
		for _, a := range access.Actions(family) {
			actions = append(actions, string(a))
		}
	}

	return cedargo.New(cedargo.WithAccessActions(actions...))
}

// inventoryFacts gives the collection and the labels of a unit from the
// inventory. One read gives both.
type inventoryFacts struct {
	reader inventory.Reader
	// ids finds the stable ID of a unit by its reference. It is nil when the
	// store has no such lookup, and the reader then lists the namespace.
	ids unitIDs
	// deleted gives the collection and the labels of a deleted unit. It is
	// nil when the store keeps no deleted units.
	deleted inventory.DeletedFactsReader
}

// unitIDs finds the stable ID of a live unit by its reference with one
// indexed read. The SQL stores implement it.
type unitIDs interface {
	UnitID(ctx context.Context, obj identity.Object) (string, bool, error)
}

// Collection implements gate.Membership.
func (f inventoryFacts) Collection(ctx context.Context, unit identity.Object) (collection.Name, error) {
	e, err := f.entry(ctx, unit)
	if err != nil {
		return "", err
	}

	if e.Collection == "" {
		return "", gate.ErrNotFound
	}

	return collection.Name(e.Collection), nil
}

// Unit implements gate.UnitSource: the current reference, the collection and the
// labels of unit from one read of its inventory entry.
func (f inventoryFacts) Unit(ctx context.Context, unit identity.Object) (gate.UnitInfo, error) {
	none := gate.UnitInfo{Current: identity.Object{}, Collection: "", Labels: nil}

	e, err := f.entry(ctx, unit)
	if err != nil {
		return none, err
	}

	current, err := identity.UnitObject(e.Tool, e.Namespace, e.Name)
	if err != nil {
		return none, fmt.Errorf("current reference of unit %s: %w", unit, err)
	}

	return gate.UnitInfo{
		Current: current.WithUnitID(e.UnitID), Collection: collection.Name(e.Collection), Labels: entryLabels(e),
	}, nil
}

// entryLabels returns the labels of e as sorted key=value strings.
func entryLabels(e inventory.Entry) []string {
	labels := make([]string, 0, len(e.Labels))
	for k, v := range e.Labels {
		labels = append(labels, k+"="+v)
	}

	slices.Sort(labels)

	return labels
}

// entry returns the inventory entry of unit. A unit that is not in the
// inventory, for example a deleted unit, gives gate.ErrNotFound.
func (f inventoryFacts) entry(ctx context.Context, unit identity.Object) (inventory.Entry, error) {
	id, err := f.unitID(ctx, unit)
	if err != nil {
		return inventory.Entry{}, err
	}

	if id == "" {
		return f.listed(ctx, unit)
	}

	e, err := f.reader.GetUnit(ctx, id)
	if errors.Is(err, inventory.ErrUnitNotFound) {
		if unit.UnitID() != "" {
			return f.deletedEntry(ctx, unit)
		}

		return inventory.Entry{}, gate.ErrNotFound
	}

	if err != nil {
		return inventory.Entry{}, fmt.Errorf("inventory unit %s: %w", id, err)
	}

	// Defense in depth: the caller names the unit by its stable ID, and the ID
	// alone selects the row. This check stays so that a reference with the ID of
	// a unit in another namespace or of another tool never reads the facts of
	// that unit. It does not rely on the authorization of the route or on the
	// stores, which key the units by namespace and tool too.
	if e.Namespace != unit.Namespace() || e.Tool != unit.Tool() {
		return inventory.Entry{}, fmt.Errorf("%w: unit %s", errUnitMismatch, unit)
	}

	return e, nil
}

// errUnitMismatch reports a stable ID whose inventory entry belongs to another
// namespace or another tool than the reference. It is not gate.ErrNotFound,
// because that error reads as a unit with no collection.
var errUnitMismatch = errors.New("the stable ID names a unit in another namespace or of another tool")

// deletedEntry returns the name, the collection and the labels of a deleted unit
// that the reference names by its stable ID. The name of the reference can be an
// old one, so it is not used. The membership of a collection stays
// until the purge, so the facts are the real ones. A unit that is neither live
// nor deleted fails closed: the error is not gate.ErrNotFound, because that
// error reads as a unit with no collection.
func (f inventoryFacts) deletedEntry(ctx context.Context, unit identity.Object) (inventory.Entry, error) {
	if f.deleted == nil {
		return inventory.Entry{}, fmt.Errorf("%w: unit %s", errNoDeletedFacts, unit)
	}

	facts, err := f.deleted.GetDeletedUnitFacts(ctx, unit.Namespace(), unit.Tool(), unit.UnitID())
	if err != nil {
		return inventory.Entry{}, fmt.Errorf("facts of deleted unit %s: %w", unit, err)
	}

	return inventory.Entry{
		LastRelease: nil,
		LastChanged: time.Time{}, Namespace: unit.Namespace(), Tool: unit.Tool(), Name: facts.Name,
		UnitID: unit.UnitID(), DisplayName: "", Status: "", ResourceCount: nil, Lock: nil, ManualLock: nil,
		Collection: facts.Collection, Labels: facts.Labels,
	}, nil
}

// errNoDeletedFacts reports a unit that is not live, in a store that keeps no
// facts of deleted units.
var errNoDeletedFacts = errors.New("the unit is not live and the store keeps no facts of deleted units")

// unitID returns the stable ID of unit: the one the reference carries, or the
// one that the store finds with one indexed read. It returns the empty ID when
// the store has no such lookup, and gate.ErrNotFound for a unit it does not
// know.
func (f inventoryFacts) unitID(ctx context.Context, unit identity.Object) (string, error) {
	if id := unit.UnitID(); id != "" || f.ids == nil {
		return id, nil
	}

	id, ok, err := f.ids.UnitID(ctx, unit)
	if err != nil {
		return "", fmt.Errorf("unit ID of %s: %w", unit, err)
	}

	if !ok {
		return "", gate.ErrNotFound
	}

	return id, nil
}

// listed finds unit in the list of its namespace. It is the way for a store
// with no indexed lookup.
func (f inventoryFacts) listed(ctx context.Context, unit identity.Object) (inventory.Entry, error) {
	entries, err := f.reader.ListUnits(ctx, unit.Namespace())
	if err != nil {
		return inventory.Entry{}, fmt.Errorf("inventory units of %s: %w", unit.Namespace(), err)
	}

	for i := range entries {
		if entries[i].Tool == unit.Tool() && entries[i].Name == unit.UnitName() {
			return entries[i], nil
		}
	}

	return inventory.Entry{}, gate.ErrNotFound
}

// principalReads reads the record and the active groups of a principal. The
// principal store of the server meets it.
type principalReads interface {
	// GetPrincipalBySubject returns the principal with the subject subject.
	// It returns principal.ErrNotFound when no such principal exists or it
	// was deleted.
	GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error)
	// ListActiveGroupIDsOf returns the stable IDs of the groups in which the
	// principal with the ID principalID has an active membership that is not
	// removed, ordered by the name of the group without regard to case. It
	// returns
	// principal.ErrNotFound when no such principal exists or it was deleted.
	ListActiveGroupIDsOf(ctx context.Context, principalID string) ([]string, error)
}

// principalSubjects gives the Subject of a principal from its credential and
// its principal record. A session of a break-glass account is outside the
// access limits, and the active groups of the record are the groups of the
// subject.
type principalSubjects struct {
	principals principalReads
}

// eligibleSubject is a principal that the policies can name and that may act. The
// record is empty, and stored is false, for a principal with no record.
type eligibleSubject struct {
	stored     bool
	record     principal.Principal
	kind       gate.PrincipalKind
	credential gate.CredentialKind
}

// Subject implements gate.SubjectSource.
func (s principalSubjects) Subject(ctx context.Context, p identity.Principal) (gate.Subject, error) {
	e, err := s.eligible(ctx, p)
	if err != nil {
		return gate.Subject{}, err
	}

	// A principal with no record has no group and is no break-glass account.
	if !e.stored {
		return gate.Subject{
			ID: p.Subject, PrincipalID: "", GroupIDs: nil, Kind: e.kind, Credential: e.credential,
			AuthAt: authAt(ctx, e.credential), BreakGlassAccount: false, Housekeeping: false, Job: nil,
		}, nil
	}

	groups, err := groupsOf(ctx, s.principals, e.record.ID)
	if err != nil {
		return gate.Subject{}, err
	}

	// Only a session of a break-glass account is outside the access limits. An
	// access token or another credential of that account is not: it meets the
	// limits as each other credential does.
	breakGlass := e.record.BreakGlass && e.credential == gate.CredentialSession

	// An exact match with a built-in record, and the credential that no client
	// can present: an access token or a look-alike record never counts.
	housekeeping := e.credential == gate.CredentialServer && principal.IsBuiltinHousekeeping(e.record)

	return gate.Subject{
		ID: p.Subject, PrincipalID: e.record.ID, GroupIDs: groups, Kind: e.kind, Credential: e.credential,
		AuthAt: authAt(ctx, e.credential), BreakGlassAccount: breakGlass, Housekeeping: housekeeping, Job: nil,
	}, nil
}

// eligible returns the kind, the credential and the record of p. It returns an error
// that wraps identity.ErrDenied for a principal that the policies cannot name or that
// may not act. It reads no groups.
func (s principalSubjects) eligible(ctx context.Context, p identity.Principal) (eligibleSubject, error) {
	var none eligibleSubject

	if strings.TrimSpace(p.Subject) == "" {
		return none, fmt.Errorf("%w: the principal has no subject", identity.ErrDenied)
	}

	kind, err := subjectKind(p.Kind)
	if err != nil {
		return none, err
	}

	credential, err := credentialOf(p)
	if err != nil {
		return none, err
	}

	record, err := s.principals.GetPrincipalBySubject(ctx, p.Subject)
	if errors.Is(err, principal.ErrNotFound) {
		// A principal with no record, for example the bootstrap admin token,
		// has no group and is no break-glass account. Its kind is empty. A
		// principal with a kind must have a record, so it fails closed.
		if p.Kind != "" {
			return none, fmt.Errorf(
				"%w: the principal %q has a kind but no record", identity.ErrDenied, p.Subject,
			)
		}

		// The policy names such a principal by its subject, and every other
		// principal by the ID of its record. A subject with the form of a
		// record ID could then meet a limit that names another principal, so
		// it fails closed. Defense in depth: the server sets the subject of a
		// principal with no record; this check stays so that a new source of
		// such principals cannot take the ID of another principal.
		if strings.HasPrefix(p.Subject, principal.IDPrefix) {
			return none, fmt.Errorf(
				"%w: the principal %q has no record and a subject with the form of a principal ID",
				identity.ErrDenied, p.Subject,
			)
		}

		return eligibleSubject{stored: false, record: none.record, kind: kind, credential: credential}, nil
	}

	if err != nil {
		return none, fmt.Errorf("principal %q: %w", p.Subject, err)
	}

	// A request label cannot make a disabled or unsupported stored principal
	// eligible. Only the bootstrap path without a record may omit the stored kind.
	if refused := eligibleRecord(p.Subject, record); refused != nil {
		return none, refused
	}

	return eligibleSubject{stored: true, record: record, kind: kind, credential: credential}, nil
}

// eligibleRecord refuses a stored principal that the gates must not treat
// as a subject: an unknown or empty stored kind, an agent, or a disabled
// principal. Each refusal names its condition, so that the audit entry of
// the denial says which rule refused.
func eligibleRecord(subject string, record principal.Principal) error {
	// Defense in depth: the store gives each record an ID. This check stays so that a
	// damaged row never counts as a principal with no record.
	if record.ID == "" {
		return fmt.Errorf("%w: the record of the principal %q has no ID", identity.ErrDenied, subject)
	}

	stored, err := principal.ParseKind(string(record.Kind))
	if err != nil {
		return fmt.Errorf(
			"%w: the principal %q has the unknown stored kind %q", identity.ErrDenied, subject, record.Kind,
		)
	}

	if stored == principal.KindAgent {
		return unsupported(fmt.Sprintf("the principal %q is an agent", subject))
	}

	// Defense in depth: the access token service and the session
	// authentication refuse a disabled principal too; this check stays so
	// that a credential that one of them let through, or a new caller of the
	// gates, cannot give a disabled principal gate facts.
	if !record.DisabledAt.IsZero() {
		return fmt.Errorf("%w: the principal %q is disabled", identity.ErrDenied, subject)
	}

	return nil
}

// unsupported returns the denial of a principal that the gates cannot name.
func unsupported(reason string) error {
	return fmt.Errorf("%w: %w: %s", identity.ErrDenied, gate.ErrPrincipalUnsupported, reason)
}

// subjectKind returns the kind of the gate subject of a request principal. It
// refuses any kind that the gates do not know, so that no such principal
// reaches a gate as a person. The empty kind stays a person: the server cannot
// name the kind of the bootstrap token, and an unnamed kind is no kind.
func subjectKind(k identity.Kind) (gate.PrincipalKind, error) {
	switch k {
	case "", identity.KindPerson:
		return gate.PrincipalPerson, nil
	case identity.KindService, identity.KindWorkload:
		return gate.PrincipalService, nil
	case identity.KindAgent:
		// An agent label alone does not establish a delegated action.
		return "", unsupported("the gates do not know an agent principal")
	default:
		return "", unsupported(fmt.Sprintf("the gates do not know the principal kind %q", k))
	}
}

// credentialOf returns the credential of the gates for p.
func credentialOf(p identity.Principal) (gate.CredentialKind, error) {
	credential, err := credentialKind(p.Credential)
	if err != nil {
		return "", err
	}

	// The server acts only as a service principal. Defense in depth: only the
	// code of the server sets this credential, and the authenticators refuse
	// it. This check does not rely on them.
	if credential == gate.CredentialServer && p.Kind != identity.KindService {
		return "", fmt.Errorf(
			"%w: the principal %q has the credential of the server and is no service", identity.ErrDenied, p.Subject,
		)
	}

	return credential, nil
}

// credentialKind returns the credential of the gates for c. The empty
// credential counts as an access token. A value that it does not know is
// refused: the gates must not treat a new kind of credential as an access
// token.
func credentialKind(c identity.Credential) (gate.CredentialKind, error) {
	switch c {
	case identity.CredentialSession:
		return gate.CredentialSession, nil
	case identity.CredentialJobToken:
		return gate.CredentialJobToken, nil
	case identity.CredentialTrustToken:
		return gate.CredentialTrustToken, nil
	case identity.CredentialAccessToken, "":
		return gate.CredentialAccessToken, nil
	case identity.CredentialServer:
		return gate.CredentialServer, nil
	default:
		return "", unsupported("the principal has an unknown kind of credential")
	}
}

// groupsOf returns the sorted stable IDs of the active groups of the principal
// with the ID principalID, each once.
func groupsOf(ctx context.Context, reads principalReads, principalID string) ([]string, error) {
	groups, err := reads.ListActiveGroupIDsOf(ctx, principalID)
	if err != nil {
		return nil, fmt.Errorf("active groups of principal %q: %w", principalID, err)
	}

	seen := make(map[string]struct{}, len(groups))
	var ids []string

	for _, id := range groups {
		if _, ok := seen[id]; ok {
			continue
		}

		seen[id] = struct{}{}

		ids = append(ids, id)
	}

	slices.Sort(ids)

	return ids, nil
}

// authAt returns the time of the last authentication of a session, or the zero
// time for every other credential and for a session with no sign-in. The zero
// time is an unknown age, so a limit that asks for a recent authentication
// forbids the call.
func authAt(ctx context.Context, credential gate.CredentialKind) time.Time {
	if credential != gate.CredentialSession {
		return time.Time{}
	}

	signIn, ok := sessionauth.SignInFrom(ctx)
	if !ok || signIn.At.IsZero() {
		return time.Time{}
	}

	return signIn.At
}

// namespaceFences gives the fence of a namespace, and the names of the namespaces,
// from the namespace service.
type namespaceFences struct {
	namespaces *namespace.Service
}

// NamespaceNames returns the name of each namespace.
func (f namespaceFences) NamespaceNames(ctx context.Context) ([]namespace.Name, error) {
	all, err := f.namespaces.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the namespaces: %w", err)
	}

	names := make([]namespace.Name, 0, len(all))
	for i := range all {
		names = append(names, all[i].Name)
	}

	return names, nil
}

// Fence implements gate.FenceSource.
func (f namespaceFences) Fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error) {
	n, err := f.namespaces.Get(ctx, ns)
	if errors.Is(err, namespace.ErrNotFound) {
		return namespace.Fence{}, gate.ErrNotFound
	}

	if err != nil {
		return namespace.Fence{}, fmt.Errorf("namespace %s: %w", ns, err)
	}

	return n.Fence(), nil
}
