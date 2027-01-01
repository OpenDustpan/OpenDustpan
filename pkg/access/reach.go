package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ServicePrincipals lists the service principals of the installation, for
// the act-as edges of a reach. Both SQL stores implement it.
type ServicePrincipals interface {
	// ListServicePrincipals returns the IDs of every service principal that
	// exists, of the installation and of every namespace, ordered by
	// subject. A deleted principal is left out. It returns no sentinel
	// error.
	ListServicePrincipals(ctx context.Context) ([]string, error)
}

// ReachConfig holds the dependencies of ReachOf. Grants, Roles, Callers,
// Principals and Settings are required. Collections answers the collection
// of a unit: nil means no unit is in a collection, so no grant on a
// collection gives anything. Units resolves the stable ID of a unit: nil
// means no grant on a unit gives anything. Settings reads
// SettingInstallationGrantsReachNamespaces: a nil port would give the default
// without a read, so the reach refuses it.
type ReachConfig struct {
	Grants      GrantLookups
	Roles       RoleStore
	Callers     Callers
	Principals  PrincipalNamespaces
	Collections UnitCollections
	Units       Units
	Settings    Settings
	// Now is the clock of the walk: a grant that has ended at Now gives no
	// reach. Nil means time.Now.
	Now func() time.Time
	// profiles answers the folder of a profile. WithProfiles sets it. Nil
	// makes the walk fail on a grant on a profile: the walk cannot tell
	// whether that grant gives something, so it refuses to answer a reach
	// that may be too small.
	profiles profileFolders
}

// WithProfiles returns a copy of c that reads the folder of a profile
// through profiles.
func (c ReachConfig) WithProfiles(profiles profileFolders) ReachConfig {
	c.profiles = profiles

	return c
}

// Reach is the set of actions on objects that one principal can do: the
// union of the actions of its grants, of the grants of its groups, and of
// the grants of each service principal that it can act as. An act-as edge
// is a hold of principal:manage-tokens on a service principal, held
// directly or through namespace:manage-principal-tokens on the namespace
// of the principal. The reach follows the direct and namespace edges
// transitively and stops on a cycle. A hold of principal:manage-tokens on
// the installation reaches no service principal through that hold, so an
// account administrator holds no operator action through it.
type Reach struct {
	entries     map[string]*reachEntry
	collections UnitCollections
	units       Units
	principals  PrincipalNamespaces
	profiles    profileFolders
	settings    Settings
	// target is set for the reach that a change gives, and nil for a caller.
	target *targetWalk
}

// reachEntry is the actions that a reach holds on one object, with the
// grant that gives each action.
type reachEntry struct {
	object  identity.Object
	actions map[identity.Action]bool
	causes  map[identity.Action]reachCause
	// own holds the first grant of each action that the root of the walk holds
	// itself or through a group, with no act-as path.
	own map[identity.Action]string
	// asPrincipal holds the first grant of each action that the root of the walk
	// reaches through an act-as path. An action can be in both maps.
	asPrincipal map[identity.Action]string
}

// reachCause is the grant that gives an action of a reach, and the act-as
// path that leads to the holder of the grant.
type reachCause struct {
	grantID string
	actAs   []string
}

// reachTarget returns the key of obj in a reach: unit:<stable ID> for a
// unit, collection:<stable ID> for a collection, and the wire form for
// every other object. A unit or a collection with no stable ID keys by its
// wire form and matches no grant, as in the store.
func reachTarget(obj identity.Object) string {
	if obj.IsUnit() {
		if obj.UnitID() == "" {
			return obj.String()
		}

		return "unit:" + obj.UnitID()
	}

	if obj.IsCollection() {
		if obj.CollectionID() == "" {
			return obj.String()
		}

		return "collection:" + obj.CollectionID()
	}

	return obj.String()
}

// Has reports whether r holds action on obj: on obj itself or on an object
// that holds it, along the chain unit, collection, namespace,
// installation, as the authorizer reads it. A grant on a deleted unit or on
// a collection with another stable ID gives nothing. It returns an error
// only when a resolver fails.
func (r Reach) Has(ctx context.Context, action identity.Action, obj identity.Object) (bool, error) {
	if err := r.asCaller(); err != nil {
		return false, err
	}

	return r.actionOn(ctx, action, obj)
}

// Covers reports whether r, the reach of a caller, holds every action of
// target on every object of target. An empty reach covers only an empty
// target. It returns an error only when a resolver fails.
func (r Reach) Covers(ctx context.Context, target Reach) (bool, error) {
	if err := errors.Join(r.asCaller(), target.asTarget()); err != nil {
		return false, err
	}

	for key := range target.entries {
		e := target.entries[key]
		if e == nil {
			continue
		}

		for action := range e.actions {
			holds, err := r.Has(ctx, action, e.object)
			if err != nil {
				return false, err
			}

			if !holds {
				return false, nil
			}
		}
	}

	return true, nil
}

// HeldAction is one action of a reach on one object.
type HeldAction struct {
	Action identity.Action
	Object identity.Object
}

// ReachRefusal is a refusal of a reach check that carries the actions of the
// reach of a principal that the caller does not hold. The audit entry of the
// refusal reads them with errors.As, so its reason needs no parsing of text.
type ReachRefusal interface {
	error
	MissingActions() []HeldAction
}

// MaxReachReasonItems bounds the actions that a reach reason names. A longer
// list ends with the count of the actions that it leaves out.
const MaxReachReasonItems = 20

// MissingActionsReason returns the audit reason of a reach refusal: the
// missing actions with their objects, sorted as Missing returns them, after
// "outside the reach of the caller: ". It names at most MaxReachReasonItems
// actions and then the count of the rest, and it stays inside the limit of
// an audit reason.
func MissingActionsReason(missing []HeldAction) string {
	return MissingActionsReasonWithin(missing, audit.MaxReasonLen)
}

// MissingActionsReasonWithin returns the text of MissingActionsReason inside
// limit bytes. It names at most MaxReachReasonItems actions and then the
// count of the rest, so a shorter text names fewer actions and grows that
// count. A limit too small for the prefix and the count cuts the text to the
// limit.
func MissingActionsReasonWithin(missing []HeldAction, limit int) string {
	const prefix = "outside the reach of the caller: "

	if limit <= 0 {
		return ""
	}

	parts := make([]string, 0, min(len(missing), MaxReachReasonItems))
	total := len(prefix)

	for i := range missing {
		if i == MaxReachReasonItems {
			break
		}

		part := string(missing[i].Action) + " on " + reasonObjectText(missing[i].Object)

		sep := ""
		if i > 0 {
			sep = ", "
		}

		rest := len(missing) - i - 1
		suffix := ""
		if rest > 0 {
			suffix = fmt.Sprintf(", and %d more", rest)
		}

		if total+len(sep)+len(part)+len(suffix) > limit {
			break
		}

		parts = append(parts, part)
		total += len(sep) + len(part)
	}

	text := prefix + strings.Join(parts, ", ")
	if len(parts) < len(missing) {
		text += fmt.Sprintf(", and %d more", len(missing)-len(parts))
	}

	if len(text) <= limit {
		return text
	}

	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}

	return text[:cut]
}

// reasonObjectText names the object of an action in a reach reason, for
// example "namespace:team", "unit:team/web" and "principal:prn-x".
func reasonObjectText(obj identity.Object) string {
	switch {
	case obj.IsServer():
		return "the installation"
	case obj.IsCaller():
		return "the caller"
	case obj.IsPrincipal():
		return obj.String()
	case obj.IsCollection():
		return "collection:" + obj.String()
	case obj.IsUnit():
		return "unit:" + obj.Namespace().String() + "/" + obj.UnitName()
	case obj.IsProfile(), obj.IsProfileFolder():
		return obj.String()
	default:
		return "namespace:" + obj.String()
	}
}

// Missing returns the actions of target that r does not hold, with the
// object of each, sorted by action and then by object. An empty result
// means that r covers target. It returns an error only when a resolver
// fails.
func (r Reach) Missing(ctx context.Context, target Reach) ([]HeldAction, error) {
	if err := errors.Join(r.asCaller(), target.asTarget()); err != nil {
		return nil, err
	}

	var out []HeldAction

	for key := range target.entries {
		e := target.entries[key]
		if e == nil {
			continue
		}

		for action := range e.actions {
			holds, err := r.Has(ctx, action, e.object)
			if err != nil {
				return nil, err
			}

			if !holds {
				out = append(out, HeldAction{Action: action, Object: e.object})
			}
		}
	}

	slices.SortFunc(out, func(a, b HeldAction) int {
		if c := strings.Compare(string(a.Action), string(b.Action)); c != 0 {
			return c
		}

		return strings.Compare(a.Object.String(), b.Object.String())
	})

	return out, nil
}

// ActionsOn returns the sorted actions that r holds on obj. It returns an
// error only when a resolver fails.
func (r Reach) ActionsOn(ctx context.Context, obj identity.Object) ([]identity.Action, error) {
	if err := r.asCaller(); err != nil {
		return nil, err
	}

	seen := map[identity.Action]bool{}

	var out []identity.Action

	for key := range r.entries {
		e := r.entries[key]
		if e == nil {
			continue
		}

		for action := range e.actions {
			holds, err := r.Has(ctx, action, obj)
			if err != nil {
				return nil, err
			}

			if !seen[action] && holds {
				seen[action] = true
				out = append(out, action)
			}
		}
	}

	sortActions(out)

	return out, nil
}

// actionOn reports whether r gives action on obj, for each kind of reach.
func (r Reach) actionOn(ctx context.Context, action identity.Action, obj identity.Object) (bool, error) {
	chain, err := r.chain(ctx, obj)
	if err != nil {
		return false, err
	}

	for i := range chain {
		if r.entryHas(reachTarget(chain[i]), action) {
			return true, nil
		}
	}

	return false, nil
}

// protection is the protected flag of a reach with one cause of the flag.
// The cause is empty when the reach is not protected.
type protection struct {
	protected bool
	cause     protectionCause
}

// protectionCause is one grant that makes a reach protected: the grant, the
// action that it gives on its object, and the act-as path to the
// principal that holds the grant.
type protectionCause struct {
	grantID string
	held    HeldAction
	actAs   []string
}

// compareCauses orders causes by the length of the act-as path, then by
// grant ID and object, then a sensitive action before a data action, then by
// action.
func compareCauses(a, b protectionCause) int {
	if c := len(a.actAs) - len(b.actAs); c != 0 {
		return c
	}

	if c := strings.Compare(a.grantID, b.grantID); c != 0 {
		return c
	}

	if c := strings.Compare(a.held.Object.String(), b.held.Object.String()); c != 0 {
		return c
	}

	// A role can give sensitive actions and data actions. The sensitive action
	// says more about the grant.
	if sa, sb := IsSensitive(a.held.Action), IsSensitive(b.held.Action); sa != sb {
		if sa {
			return -1
		}

		return 1
	}

	return strings.Compare(string(a.held.Action), string(b.held.Action))
}

// protected reports whether r holds an action that protects a group on an object that
// is not confined to one namespace. An action that no family classifies
// returns ErrUnknownAction, so that a new action fails closed.
func (r Reach) protected(ctx context.Context) (protection, error) {
	var causes []protectionCause

	for key := range r.entries {
		e := r.entries[key]
		if e == nil {
			continue
		}

		installWide, err := r.protectedObject(ctx, e.object)
		if err != nil {
			return protection{}, err
		}

		for action := range e.actions {
			// An action that no family classifies fails the check closed,
			// also on an object that is confined to one namespace.
			if _, known := FamilyOf(action); !known {
				return protection{}, fmt.Errorf("%w: %q", ErrUnknownAction, action)
			}

			if installWide && protectsGroup(action) {
				c := e.causes[action]
				held := HeldAction{Action: action, Object: e.object}
				causes = append(causes, protectionCause{grantID: c.grantID, held: held, actAs: slices.Clone(c.actAs)})
			}
		}
	}

	if len(causes) == 0 {
		var none protection

		return none, nil
	}

	// The first cause in a fixed order: the same group gives the same cause
	// on each read.
	return protection{protected: true, cause: slices.MinFunc(causes, compareCauses)}, nil
}

// protectedObject reports whether a protecting action on obj makes a group
// protected: the installation, or a principal of the installation. A
// namespace, a collection, a unit, and a principal of a namespace are
// confined to one namespace. A disabled principal of the installation
// counts: the server can enable it again, so an act-as right on it is not
// an action that one namespace confines.
func (r Reach) protectedObject(ctx context.Context, obj identity.Object) (bool, error) {
	kind, ok := KindOf(obj)
	if !ok {
		// Defense in depth: the store rejects a grant on an object that has
		// no kind, and this check stays so that a new caller cannot skip
		// it. The check does not rely on the store.
		return false, fmt.Errorf("%w: object kind of %q", ErrInvalid, obj.String())
	}

	return r.protectedKind(ctx, obj, kind)
}

// protectedKind reports whether a protecting action on obj of the given kind
// makes a group protected. KindOf is the source of the kind. A principal
// that does not exist gives no protection: an unknown principal holds
// nothing.
func (r Reach) protectedKind(ctx context.Context, obj identity.Object, kind ObjectKind) (bool, error) {
	switch kind {
	case ObjectInstallation:
		return true, nil
	case ObjectPrincipal:
		if r.principals == nil {
			return false, fmt.Errorf("%w: principals", ErrMissingDependency)
		}

		rec, err := r.principals.GetPrincipal(ctx, obj.PrincipalID())
		if errors.Is(err, principal.ErrNotFound) {
			// A grant on a principal that no longer exists gives no
			// installation-wide power: an unknown principal has an empty
			// reach too.
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("read principal %q: %w", obj.PrincipalID(), err)
		}

		return rec.Namespace == "", nil
	case ObjectNamespace, ObjectCollection, ObjectUnit, ObjectProfileFolder, ObjectProfile:
		return false, nil
	default:
		// Defense in depth: KindOf returns one of the kinds above, and a
		// kind that this check does not know must fail closed.
		return false, fmt.Errorf("%w: object kind %q", ErrInvalid, kind)
	}
}

// entryHas reports whether the entry under key holds action. A missing or nil
// entry holds nothing.
func (r Reach) entryHas(key string, action identity.Action) bool {
	e, ok := r.entries[key]

	return ok && e != nil && e.actions[action]
}

// reachAdd puts action on obj in r, given by cause. The first cause of an
// action stays.
func reachAdd(r *Reach, obj identity.Object, action identity.Action, cause reachCause) {
	if r.entries == nil {
		r.entries = map[string]*reachEntry{}
	}

	key := reachTarget(obj)
	e, ok := r.entries[key]

	if !ok || e == nil {
		e = &reachEntry{
			object: obj, actions: map[identity.Action]bool{}, causes: map[identity.Action]reachCause{},
			own: map[identity.Action]string{}, asPrincipal: map[identity.Action]string{},
		}
		r.entries[key] = e
	}

	if e.actions == nil {
		e.actions = map[identity.Action]bool{}
	}

	e.actions[action] = true

	if e.causes == nil {
		e.causes = map[identity.Action]reachCause{}
	}

	if _, kept := e.causes[action]; !kept {
		e.causes[action] = cause
	}

	if e.own == nil {
		e.own = map[identity.Action]string{}
	}

	if e.asPrincipal == nil {
		e.asPrincipal = map[identity.Action]string{}
	}

	from := e.asPrincipal
	if len(cause.actAs) == 0 {
		from = e.own
	}

	if _, kept := from[action]; !kept {
		from[action] = cause.grantID
	}
}

// throughPrincipals returns the actions of held that r reaches on their object
// through an act-as path, also when r holds them itself too.
func (r Reach) throughPrincipals(held []HeldAction) []HeldAction {
	var out []HeldAction

	for i := range held {
		e := r.entries[reachTarget(held[i].Object)]
		if e != nil && e.asPrincipal[held[i].Action] != "" {
			out = append(out, held[i])
		}
	}

	return out
}

// ownHas reports whether r holds action on obj with no act-as path, along the
// same chain as Has. It returns an error only when a resolver fails.
func (r Reach) ownHas(ctx context.Context, action identity.Action, obj identity.Object) (bool, error) {
	chain, err := r.chain(ctx, obj)
	if err != nil {
		return false, err
	}

	for i := range chain {
		if e := r.entries[reachTarget(chain[i])]; e != nil && e.own[action] != "" {
			return true, nil
		}
	}

	return false, nil
}

// ReachOf returns the reach of the principal with the ID id: the actions
// of its grants, of the grants of its groups, and of the grants of each
// service principal that it can act as through principal:manage-tokens,
// followed transitively. An unknown or deleted principal has an empty
// reach. A grant whose role no longer exists gives nothing, as does a grant
// on a deleted unit or on a collection with another stable ID.
//
// A direct act-as edge and a namespace edge reach every target. A hold of
// principal:manage-tokens on the installation reaches no service principal
// through that hold: a principal with it reaches the actions of a service
// principal only through its own grants and its own edges. A disabled
// principal is never an act-as target: its tokens do not work. ReachOf is
// the reach of a caller. Use TargetReachOf for the target of a change.
//
// An act-as edge comes from a grant that holds principal:manage-tokens on
// a service principal directly, or from a grant that holds
// namespace:manage-principal-tokens on a namespace, which reaches the
// service principals of that namespace. A workload trust rule adds no edge:
// a create of a rule needs principal:manage-tokens on the principal of the
// rule, so a principal that can make a rule already reaches that principal
// through the grant that gives the action. The issuer of a rule is outside
// the installation and holds no grant.
func ReachOf(ctx context.Context, cfg ReachConfig, id string) (Reach, error) {
	return walkPrincipal(ctx, cfg, id, "")
}

// TokenIssuerReach returns the reach for the protected group comparison.
// No path through the recipient can prove that the issuer has independent
// authority. A person who makes a personal token keeps its own reach.
func TokenIssuerReach(ctx context.Context, cfg ReachConfig, issuer, recipient string) (Reach, error) {
	if !validSubjectID(recipient) || !validSubjectID(issuer) {
		return Reach{}, fmt.Errorf("%w: invalid principal ID", ErrInvalid)
	}
	if issuer == recipient {
		return ReachOf(ctx, cfg, issuer)
	}
	return walkPrincipal(ctx, cfg, issuer, recipient)
}

func walkPrincipal(ctx context.Context, cfg ReachConfig, id, excluded string) (Reach, error) {
	if err := checkReachConfig(cfg); err != nil {
		return Reach{}, err
	}

	w := newReachWalker(cfg, id)
	w.excluded = excluded
	w.enqueue(id, "")

	if err := w.close(ctx); err != nil {
		return Reach{}, err
	}

	return w.finish(ctx)
}

// checkReachConfig returns ErrMissingDependency for a reach config that
// lacks a required port.
func checkReachConfig(cfg ReachConfig) error {
	switch {
	case cfg.Grants == nil:
		return fmt.Errorf("%w: grants", ErrMissingDependency)
	case cfg.Roles == nil:
		return fmt.Errorf("%w: roles", ErrMissingDependency)
	case cfg.Callers == nil:
		return fmt.Errorf("%w: callers", ErrMissingDependency)
	case cfg.Principals == nil:
		return fmt.Errorf("%w: principals", ErrMissingDependency)
	case cfg.Settings == nil:
		return fmt.Errorf("%w: settings", ErrMissingDependency)
	default:
		return nil
	}
}

// Protected reports whether the group with the ID groupID is a protected
// group: the reach of the group alone holds a protecting action on the
// installation or on a principal of the installation. These are each
// sensitive action (IsSensitive) and each data action that the roles viewer
// and auditor do not hold. A namespace, a collection, a unit and a principal
// of a namespace are confined to one namespace, so an action on them does not
// make the group protected.
//
// A grant whose action no family classifies makes the check return an
// error: a new action fails closed until it is classified. On an error the
// result is false with the error, and a caller must treat the group as
// protected: the check failed, so it cannot say that the group is not
// protected.
func Protected(ctx context.Context, cfg ReachConfig, groupID string) (bool, error) {
	group, err := GroupTargetReachOf(ctx, cfg, groupID)
	if err != nil {
		return false, err
	}

	return group.ProtectedBy(ctx, nil)
}

// emptyReach returns the reach with no entries over cfg.
func emptyReach(cfg ReachConfig) Reach {
	return Reach{
		entries:     map[string]*reachEntry{},
		collections: cfg.Collections,
		units:       cfg.Units,
		principals:  cfg.Principals,
		profiles:    cfg.profiles,
		settings:    cfg.Settings,
		target:      nil,
	}
}

// reachWalker collects the grants of a reach breadth first.
type reachWalker struct {
	cfg           ReachConfig
	root          string
	target        bool
	excluded      string
	queue         []string
	visited       map[string]bool
	queued        map[string]bool
	disabled      map[string]bool
	grants        map[string]Grant
	roles         map[string]Role
	namespaceBots map[namespace.Name][]string
	// namespaces holds the ID of the first grant that gives an act-as edge
	// to the service principals of each namespace.
	namespaces map[namespace.Name]string
	// holders holds the ID of the principal whose grants the walk read for
	// each grant ID: "" for a grant of the group of the walk.
	holders map[string]string
	// edges holds the ID of the grant that first queued each principal.
	edges map[string]string
}

// newReachWalker returns a walker over cfg for the principal root.
func newReachWalker(cfg ReachConfig, root string) *reachWalker {
	return &reachWalker{
		cfg: cfg, root: root, target: false, excluded: "", queue: nil,
		visited: map[string]bool{}, queued: map[string]bool{}, disabled: map[string]bool{},
		grants: map[string]Grant{}, roles: map[string]Role{},
		namespaceBots: map[namespace.Name][]string{}, namespaces: map[namespace.Name]string{},
		holders: map[string]string{}, edges: map[string]string{},
	}
}

// enqueue adds id to the queue once. grantID is the grant that gives the
// act-as edge to id, or "" for the root.
func (w *reachWalker) enqueue(id, grantID string) {
	if id == "" || id == w.excluded || w.visited[id] || w.queued[id] {
		return
	}

	w.queued[id] = true
	w.edges[id] = grantID
	w.queue = append(w.queue, id)
}

// close visits each queued principal and queues its act-as targets until
// nothing is left.
func (w *reachWalker) close(ctx context.Context) error {
	for len(w.queue) > 0 {
		next := w.queue[0]
		w.queue = w.queue[1:]

		if err := w.visit(ctx, next); err != nil {
			return err
		}

		if err := w.expand(ctx); err != nil {
			return err
		}
	}

	return nil
}

// visit adds the grants of one principal and queues the principals that
// its new grants can act as. An unknown or deleted principal adds none. A
// disabled principal other than the root adds none: its tokens do not work,
// so it is no act-as target. In a target walk it adds its grants.
func (w *reachWalker) visit(ctx context.Context, id string) error {
	w.visited[id] = true

	rec, err := w.cfg.Principals.GetPrincipal(ctx, id)
	if errors.Is(err, principal.ErrNotFound) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read principal %q: %w", id, err)
	}

	if !rec.DisabledAt.IsZero() {
		w.disabled[id] = true

		if !w.target && id != w.root {
			return nil
		}
	}

	subjects, err := w.subjectsOf(ctx, rec)
	if err != nil {
		return fmt.Errorf("read subjects of caller: %w", err)
	}

	// Defense in depth: the principal service and the restore check refuse
	// a group membership of a principal of a namespace; this check stays so
	// that a row from any other source widens no reach. It does not rely on
	// those layers.
	subjects, err = confineSubjectsOf(ctx, subjects, rec.ID, w.cfg.Principals)
	if err != nil {
		return fmt.Errorf("confine subjects of %q: %w", id, err)
	}

	var fresh []Grant

	for _, subject := range subjects {
		grants, err := w.cfg.Grants.GrantsOf(ctx, subject)
		if err != nil {
			return fmt.Errorf("read grants of %s: %w", subject.String(), err)
		}

		// Defense in depth: the store reads only the subject that it is
		// asked for. This check stays so that a grant of another subject,
		// for example a namespace principal, never counts for this one.
		if subjectErr := requireGrantSubject(subject, grants); subjectErr != nil {
			return subjectErr
		}

		// Defense in depth: the store and the restore check refuse a grant
		// of a principal of a namespace on another namespace; this check
		// stays so that a row from any other source widens no reach.
		grants, err = confineGrantsOf(ctx, grants, w.cfg.Principals)
		if err != nil {
			return fmt.Errorf("confine grants of %s: %w", subject.String(), err)
		}

		// Defense in depth: the grant expiry sweep ends an expired grant, and
		// the service bounds its expiry. A read that gives authority drops it
		// here because the sweep runs on a timer and can fail.
		grants = liveGrants(grants, w.now())

		fresh = append(fresh, w.remember(grants, id)...)
	}

	return w.follow(ctx, fresh)
}

// subjectsOf returns the subjects of the principal rec for the kind of walk.
func (w *reachWalker) subjectsOf(ctx context.Context, rec principal.Principal) ([]Subject, error) {
	if w.target {
		return targetSubjects(ctx, w.cfg.Callers, rec.ID, rec.Subject)
	}

	return w.cfg.Callers.SubjectsOf(ctx, rec.Subject)
}

// seedGroup adds the grants of the group with the ID groupID and queues
// the principals that its new grants can act as. It reads no grant of a
// member as a person.
func (w *reachWalker) seedGroup(ctx context.Context, groupID string) error {
	subject := Subject{Kind: SubjectGroup, ID: groupID}

	grants, err := w.cfg.Grants.GrantsOf(ctx, subject)
	if err != nil {
		return fmt.Errorf("read grants of %s: %w", subject.String(), err)
	}

	// Defense in depth: same checks as in visit. A hostile port could answer
	// a group read with the grant of a principal of a namespace; these
	// checks stay so that such a row gives no reach. They do not rely on the
	// store. requireGrantSubject alone stops a grant of another subject, so
	// confineGrantsOf matters here only if requireGrantSubject is changed or
	// removed; it stays for that case, and requireGrantSubject does not rely
	// on it.
	if subjectErr := requireGrantSubject(subject, grants); subjectErr != nil {
		return subjectErr
	}

	grants, err = confineGrantsOf(ctx, grants, w.cfg.Principals)
	if err != nil {
		return fmt.Errorf("confine grants of %s: %w", subject.String(), err)
	}

	// Defense in depth: same expiry check as in visit; it does not rely on the
	// sweep.
	grants = liveGrants(grants, w.now())

	return w.follow(ctx, w.remember(grants, ""))
}

// now returns the time of the walk clock. A nil clock reads time.Now.
func (w *reachWalker) now() time.Time {
	if w.cfg.Now == nil {
		return time.Now()
	}

	return w.cfg.Now()
}

// requireGrantSubject returns ErrInvalid when a grant is not a grant of
// subject: the store answered for another subject, so the walk fails closed.
func requireGrantSubject(subject Subject, grants []Grant) error {
	for i := range grants {
		if grants[i].Subject != subject {
			return fmt.Errorf("%w: grant %s of subject %s that the read did not ask for (want %s)",
				ErrInvalid, grants[i].ID, grants[i].Subject.String(), subject.String())
		}
	}

	return nil
}

// remember records grants that the walker does not hold yet, read for the
// principal holder ("" for the group of the walk), and returns them.
func (w *reachWalker) remember(grants []Grant, holder string) []Grant {
	fresh := make([]Grant, 0, len(grants))

	for i := range grants {
		if _, done := w.grants[grants[i].ID]; done {
			continue
		}

		w.grants[grants[i].ID] = grants[i]
		w.holders[grants[i].ID] = holder
		fresh = append(fresh, grants[i])
	}

	return fresh
}

// follow records the act-as targets of grants: the service principals that
// a hold of principal:manage-tokens reaches directly or through a
// namespace.
func (w *reachWalker) follow(ctx context.Context, grants []Grant) error {
	roles, err := w.rolesOf(ctx, grants)
	if err != nil {
		return err
	}

	for i := range grants {
		role, ok := roles[grants[i].Role]
		if !ok {
			continue
		}

		if role.Has(identity.ActionPrincipalManageTokens) {
			obj := grants[i].Object

			if obj.IsPrincipal() {
				w.enqueue(obj.PrincipalID(), grants[i].ID)
			}
		}

		if role.Has(identity.ActionNamespaceManagePrincipalTokens) {
			if kind, _ := KindOf(grants[i].Object); kind == ObjectNamespace {
				keepFirst(w.namespaces, grants[i].Object.Namespace(), grants[i].ID)
			}
		}
	}

	return nil
}

// expand queues the service principals of each namespace-wide act-as edge
// found so far.
func (w *reachWalker) expand(ctx context.Context) error {
	for ns, grantID := range w.namespaces {
		if _, done := w.namespaceBots[ns]; done {
			continue
		}

		ids, err := w.namespacePrincipals(ctx, ns)
		if err != nil {
			return err
		}

		w.namespaceBots[ns] = ids

		for _, id := range ids {
			w.enqueue(id, grantID)
		}
	}

	return nil
}

// namespacePrincipals returns the IDs of the enabled principals of the
// namespace ns that exist, in subject order. A disabled principal is no
// act-as target of a caller. A target walk includes it.
func (w *reachWalker) namespacePrincipals(ctx context.Context, ns namespace.Name) ([]string, error) {
	var out []string

	after := ""

	for {
		rows, _, err := w.cfg.Principals.ListNamespacePrincipals(
			ctx,
			ns,
			principal.Query{After: after, Low: "", High: "", Limit: principal.MaxLimit, InstallationOnly: false},
		)
		if err != nil {
			return nil, fmt.Errorf("list principals of namespace %q: %w", ns.String(), err)
		}

		if len(rows) == 0 {
			return out, nil
		}

		for i := range rows {
			// Defense in depth: visit also gives a disabled principal nothing
			// in the reach of a caller. This filter does not rely on it.
			if w.target || rows[i].DisabledAt.IsZero() {
				out = append(out, rows[i].ID)
			}
		}

		if len(rows) < principal.MaxLimit {
			return out, nil
		}

		after, err = nextPrincipalCursor(ns, after, rows)
		if err != nil {
			return nil, err
		}
	}
}

// rolesOf returns the roles of grants by ID: the built-in roles from code
// and the custom roles in one query. A role that no longer exists is left
// out, so its grants give nothing.
func (w *reachWalker) rolesOf(ctx context.Context, grants []Grant) (map[string]Role, error) {
	get := func(id string) (Role, bool) {
		r, ok := w.roles[id]

		return r, ok
	}
	keep := func(r Role) {
		w.roles[r.ID] = r
	}

	return rolesByID(ctx, grants, get, keep, w.cfg.Roles)
}

// finish builds the reach from the collected grants. A grant on a deleted
// unit or on a collection with another stable ID gives nothing.
func (w *reachWalker) finish(ctx context.Context) (Reach, error) {
	out := emptyReach(w.cfg)

	grants := make([]Grant, 0, len(w.grants))
	for id := range w.grants {
		grants = append(grants, w.grants[id])
	}

	// The order makes the cause of each action the same on each walk.
	slices.SortFunc(grants, func(a, b Grant) int { return strings.Compare(a.ID, b.ID) })

	roles, err := w.rolesOf(ctx, grants)
	if err != nil {
		return Reach{}, err
	}

	live, err := w.liveUnits(ctx, grants)
	if err != nil {
		return Reach{}, err
	}

	for i := range grants {
		role, ok := roles[grants[i].Role]
		if !ok {
			continue
		}

		gives, err := w.grantLive(ctx, grants[i].Object, live)
		if err != nil {
			return Reach{}, err
		}

		if !gives {
			continue
		}

		for _, action := range role.Actions {
			if givenOn(action, grants[i].Object) {
				reachAdd(&out, grants[i].Object, action, w.causeOf(grants[i].ID))
			}
		}
	}

	w.deriveNamespaceTokens(&out, grants, roles)

	return out, nil
}

// liveUnits returns the stable IDs of the units of grants that exist. With
// no unit port no unit is live, so no grant on a unit gives anything.
func (w *reachWalker) liveUnits(ctx context.Context, grants []Grant) (map[string]bool, error) {
	live := map[string]bool{}

	if w.cfg.Units == nil {
		return live, nil
	}

	var ids []string

	for i := range grants {
		if id := grants[i].Object.UnitID(); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}

	if len(ids) == 0 {
		return live, nil
	}

	current, err := w.cfg.Units.UnitObjects(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("read units of grants: %w", err)
	}

	for id := range current {
		live[id] = true
	}

	return live, nil
}

// grantLive reports whether the grant on obj still gives something: a unit
// that exists, a collection that still holds its stable ID, a profile that
// is live, or any other object.
func (w *reachWalker) grantLive(
	ctx context.Context, obj identity.Object, live map[string]bool,
) (bool, error) {
	switch {
	case obj.IsUnit():
		return live[obj.UnitID()], nil
	case obj.IsCollection():
		return w.liveCollection(ctx, obj)
	case obj.IsProfile():
		return w.liveProfile(ctx, obj)
	default:
		return true, nil
	}
}

// liveProfile reports whether obj names a live profile. With no profile port
// it fails: a reach that leaves out a grant on a profile may be too small,
// and a cover check that reads it would approve too much.
func (w *reachWalker) liveProfile(ctx context.Context, obj identity.Object) (bool, error) {
	if w.cfg.profiles == nil {
		return false, fmt.Errorf("%w: profiles, to read the grant on %q", ErrMissingDependency, obj.String())
	}

	_, found, err := profileFolderOf(ctx, obj, w.cfg.profiles)

	return found, err
}

// liveCollection reports whether obj names the collection that holds its
// stable ID now. It is false when no collection port answers, and when the
// name is gone or has another ID.
func (w *reachWalker) liveCollection(ctx context.Context, obj identity.Object) (bool, error) {
	if w.cfg.Collections == nil {
		return false, nil
	}

	id, found, err := w.cfg.Collections.CollectionID(ctx, obj)
	if err != nil {
		return false, fmt.Errorf("read collection %q: %w", obj.String(), err)
	}

	return found && id == obj.CollectionID(), nil
}

// deriveNamespaceTokens adds principal:manage-tokens on each service
// principal of a namespace where a grant holds
// namespace:manage-principal-tokens. A grant on the namespace gives no
// other action on the principal.
func (w *reachWalker) deriveNamespaceTokens(out *Reach, grants []Grant, roles map[string]Role) {
	namespaces := map[namespace.Name]string{}

	for i := range grants {
		role, ok := roles[grants[i].Role]
		if !ok {
			continue
		}

		if role.Has(identity.ActionNamespaceManagePrincipalTokens) {
			if kind, _ := KindOf(grants[i].Object); kind == ObjectNamespace {
				keepFirst(namespaces, grants[i].Object.Namespace(), grants[i].ID)
			}
		}
	}

	for ns, grantID := range namespaces {
		for _, id := range w.namespaceBots[ns] {
			if w.target || !w.disabled[id] {
				reachAdd(out, identity.PrincipalObject(id), identity.ActionPrincipalManageTokens, w.causeOf(grantID))
			}
		}
	}
}

// keepFirst puts grantID for ns in m when m holds no grant for ns yet.
func keepFirst(m map[namespace.Name]string, ns namespace.Name, grantID string) {
	if _, kept := m[ns]; !kept {
		m[ns] = grantID
	}
}

// causeOf returns the cause of the actions of the grant with the ID
// grantID: the grant and the act-as path from the root of the walk to the
// principal that holds the grant. The path holds no principal twice: the
// walk queues each principal once, so the edges make a tree.
func (w *reachWalker) causeOf(grantID string) reachCause {
	var path []string

	seen := map[string]bool{}

	for holder := w.holders[grantID]; holder != "" && holder != w.root && !seen[holder]; {
		seen[holder] = true
		path = append(path, holder)
		holder = w.holders[w.edges[holder]]
	}

	slices.Reverse(path)

	return reachCause{grantID: grantID, actAs: path}
}

// chain returns obj and every object that holds it, innermost first, as the
// authorizer reads it.
func (r Reach) chain(ctx context.Context, obj identity.Object) ([]identity.Object, error) {
	reaches, err := InstallationGrantsReachNamespaces(ctx, r.settings)
	if err != nil {
		return nil, err
	}

	ports := chainPorts{
		collections: r.collections, resolveUnit: r.withUnitID, principals: r.principals, profiles: r.profiles,
		reachesNamespaces: reaches,
	}

	return chainObjects(ctx, obj, ports)
}

// withUnitID returns the unit obj with its stable ID. A unit that already
// has one, that does not exist, or queried with no unit port, keeps what it
// has: a grant on the unit then matches nothing.
func (r Reach) withUnitID(ctx context.Context, obj identity.Object) (identity.Object, error) {
	if obj.UnitID() != "" || r.units == nil {
		return obj, nil
	}

	id, found, err := r.units.UnitID(ctx, obj)
	if err != nil {
		return obj, fmt.Errorf("read unit ID: %w", err)
	}

	if !found {
		return obj, nil
	}

	return obj.WithUnitID(id), nil
}

// ProtectedTokenGroups returns the reach of each protected group of the
// recipient. SubjectsOf reads active memberships. Check protection on the
// same reach that the issuer must cover. A failed read refuses the issue.
func ProtectedTokenGroups(
	ctx context.Context,
	cfg ReachConfig,
	recipient principal.Principal,
) (map[string]Reach, error) {
	if err := checkReachConfig(cfg); err != nil {
		return nil, err
	}
	subjects, err := cfg.Callers.SubjectsOf(ctx, recipient.Subject)
	if err != nil {
		return nil, fmt.Errorf("read token recipient memberships: %w", err)
	}
	// Defense in depth: the store resolves a subject to a stable ID. A
	// deleted and recreated principal must not supply another membership set.
	id, _, err := principalSubjectOf(subjects)
	if err != nil {
		return nil, err
	}
	if id == "" || id != recipient.ID {
		return nil, fmt.Errorf("%w: token recipient changed", ErrInvalid)
	}
	groups := make(map[string]Reach)
	for _, subject := range subjects {
		if subject.Kind != SubjectGroup {
			continue
		}
		reach, err := GroupTargetReachOf(ctx, cfg, subject.ID)
		if err != nil {
			return nil, err
		}
		protection, err := reach.protected(ctx)
		if err != nil {
			return nil, err
		}
		if protection.protected {
			groups[subject.ID] = reach
		}
	}
	return groups, nil
}
