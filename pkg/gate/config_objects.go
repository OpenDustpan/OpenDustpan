package gate

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Audit actions of the writes of gates and access limits. They name the
// entry only. The authorization action of the route is a different value.
const (
	AuditSetGate           = "namespace:set-gate"
	AuditDeleteGate        = "namespace:delete-gate"
	AuditSetAccessLimit    = "namespace:set-access-limit"
	AuditDeleteAccessLimit = "namespace:delete-access-limit"
)

// Audit actions of the writes of gates and access limits at the installation
// scope. They name the entry only.
const (
	AuditInstallationSetGate           = "installation:set-gate"
	AuditInstallationDeleteGate        = "installation:delete-gate"
	AuditInstallationSetAccessLimit    = "installation:set-access-limit"
	AuditInstallationDeleteAccessLimit = "installation:delete-access-limit"
)

// MaxMessageBytes bounds the message of a gate.
const MaxMessageBytes = 1024

// MaxReasonBytes bounds the reason of a write that makes a final gate weaker.
const MaxReasonBytes = 1024

// Gates returns the gates stored at scope, ordered by ID. It returns none of
// a wider scope. The State of each gate is empty: the state is computed when
// the server evaluates the gate.
func (s *ConfigService) Gates(ctx context.Context, scope Scope) ([]Gate, error) {
	if err := requireScope(scope, useRead); err != nil {
		return nil, err
	}

	gates, err := s.store.Gates().List(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("list the gates: %w", err)
	}

	return gates, nil
}

// Gate returns the gate id of scope, or ErrNotFound.
func (s *ConfigService) Gate(ctx context.Context, scope Scope, id ID) (Gate, error) {
	if err := requireScope(scope, useRead); err != nil {
		return Gate{}, err
	}

	g, err := s.store.Gates().Get(ctx, scope, id)
	if err != nil {
		return Gate{}, fmt.Errorf("read the gate: %w", err)
	}

	return g, nil
}

// PutGate checks g with the engine, stores it at g.Scope and returns it with
// its new version. With prev 0, g must be new, else prev is the stored
// version. reason is the reason of a write that makes a final gate weaker.
// e holds the caller: the service sets its namespace, time, object, kind,
// outcome and changes. The changes of e may hold only the changes of
// HeldLockChanges for g: the locks that are held on units in the scope of the
// gate and that the caller accepted. A held lock is not changed by the gate,
// and the entry names each one. Any other change of e is refused with
// ErrInvalid. e holds the caller: the service sets its namespace, time, object, kind,
// outcome and changes. A change of the mode adds the old and the new mode to
// the changes of the entry.
//
// It returns ErrInvalid for a gate that is not valid or that the engine
// refuses (a *CheckError), ErrLimit above MaxGatesPerScope or MaxConditionBytes,
// ErrFinal for a write that a final gate forbids, ErrConflict for a stale
// version, ErrUnavailable when the service has no engine or the engine does
// not answer, and the fence errors of Objects.
func (s *ConfigService) PutGate(ctx context.Context, g Gate, prev int64, reason string, e audit.Entry) (Gate, error) {
	if err := requireScope(g.Scope, useWrite); err != nil {
		return Gate{}, err
	}

	if err := validateGate(g); err != nil {
		return Gate{}, err
	}

	if err := validateReason(reason); err != nil {
		return Gate{}, err
	}

	heldLocks, err := acceptedHeldLocks(g.ID, e.Changes)
	if err != nil {
		return Gate{}, err
	}

	checked, err := s.checkGate(ctx, g)
	if err != nil {
		return Gate{}, err
	}

	g = checked

	object := g.Scope.Key() + "/gates/" + string(g.ID)

	fence, entry, err := s.prepare(ctx, g.Scope, e, object, writeSetGate)
	if err != nil {
		return Gate{}, err
	}

	entry.Changes = putChanges("gate/"+string(g.ID), prev)

	if prev > 0 {
		entry.Changes = append(entry.Changes, s.modeChange(ctx, g)...)
	}

	entry.Changes = withReason(entry.Changes, reason)
	entry.Changes = append(entry.Changes, heldLocks...)

	version, err := s.store.Gates().Put(ctx, g, prev, fence, entry)
	if err != nil {
		return Gate{}, fmt.Errorf("store the gate: %w", err)
	}

	g.Version = version

	return g, nil
}

// modeChange returns the audit change of a switch of the mode of g, or none
// when the stored gate has the mode of g or cannot be read. The read only
// labels the entry: the store checks the version of the write itself.
func (s *ConfigService) modeChange(ctx context.Context, g Gate) []audit.Change {
	old, err := s.store.Gates().Get(ctx, g.Scope, g.ID)
	if err != nil || old.Mode == g.Mode {
		return nil
	}

	from := string(old.Mode)

	return []audit.Change{{
		Key: "gate/" + string(g.ID) + ".mode", Old: &from, New: string(g.Mode), Layer: "", TakesEffect: "",
	}}
}

// DeleteGate removes ref.ID of ref.Scope when its version is ref.Version.
// reason is the reason of the delete of a final gate. It returns ErrNotFound
// for an unknown gate, ErrConflict for another version and ErrFinal for a
// final gate with no reason.
func (s *ConfigService) DeleteGate(ctx context.Context, ref ObjectRef, reason string, e audit.Entry) error {
	if err := validateReason(reason); err != nil {
		return err
	}

	changes := withReason(deleteChanges("gate/"+string(ref.ID), ref.Version), reason)

	return s.deleteObject(ctx, ref, e, deleteSpec{
		segment: "gates", action: writeDeleteGate, noun: "gate", changes: changes,
		remove: func(fence namespace.Fence, entry audit.Entry) error {
			return s.store.Gates().Delete(ctx, ref, fence, entry)
		},
	})
}

// AccessLimits returns the access limits stored at scope, ordered by ID. It
// returns none of a wider scope.
func (s *ConfigService) AccessLimits(ctx context.Context, scope Scope) ([]AccessLimit, error) {
	if err := requireScope(scope, useRead); err != nil {
		return nil, err
	}

	limits, err := s.store.AccessLimits().List(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("list the access limits: %w", err)
	}

	return limits, nil
}

// AccessLimit returns the access limit id of scope, or ErrNotFound.
func (s *ConfigService) AccessLimit(ctx context.Context, scope Scope, id ID) (AccessLimit, error) {
	if err := requireScope(scope, useRead); err != nil {
		return AccessLimit{}, err
	}

	l, err := s.store.AccessLimits().Get(ctx, scope, id)
	if err != nil {
		return AccessLimit{}, fmt.Errorf("read the access limit: %w", err)
	}

	return l, nil
}

// PutAccessLimit checks l with the engine, stores it at l.Scope and returns
// it with its new version. The version rules and the entry follow PutGate.
// It returns ErrInvalid for a limit that is not valid or that the engine
// refuses, which includes a policy with the effect permit. It returns an
// error that wraps ErrLimitGroupReach when the text names a group and caller
// may not manage groups, and ErrUnavailable when that cannot be decided.
func (s *ConfigService) PutAccessLimit(
	ctx context.Context, l AccessLimit, prev int64, caller identity.Principal, e audit.Entry,
) (AccessLimit, error) {
	if err := requireScope(l.Scope, useWrite); err != nil {
		return AccessLimit{}, err
	}

	if err := validateAccessLimit(l); err != nil {
		return AccessLimit{}, err
	}

	if err := s.checkPolicy(ctx, Schema{Version: accessSchema(), PathSets: nil}, accessLimitPolicy(l)); err != nil {
		return AccessLimit{}, err
	}

	if err := s.checkLimitGroupReach(ctx, caller, l.Policy); err != nil {
		return AccessLimit{}, err
	}

	others, err := s.checkNoLockout(ctx, l, caller)
	if err != nil {
		return AccessLimit{}, err
	}

	object := l.Scope.Key() + "/access-limits/" + string(l.ID)

	fence, entry, err := s.prepare(ctx, l.Scope, e, object, writeSetAccessLimit)
	if err != nil {
		return AccessLimit{}, err
	}

	entry.Changes = putChanges("access-limit/"+string(l.ID), prev)

	version, err := s.store.AccessLimits().PutChecked(ctx, l, CheckedWrite{Prev: prev, Others: others}, fence, entry)
	if err != nil {
		return AccessLimit{}, fmt.Errorf("store the access limit: %w", err)
	}

	l.Version = version

	return l, nil
}

// checkLimitGroupReach checks that caller may name the groups of the text
// of an access limit. Every save path of an access limit goes through
// PutAccessLimit, so each one runs this check. With no port, it refuses:
// fail closed.
func (s *ConfigService) checkLimitGroupReach(ctx context.Context, caller identity.Principal, text string) error {
	if s.reach == nil {
		return fmt.Errorf("%w: no check of the groups of an access limit is configured", ErrUnavailable)
	}

	if err := s.reach(ctx, caller, text); err != nil {
		return fmt.Errorf("check the groups of the access limit: %w", err)
	}

	return nil
}

// DeleteAccessLimit removes ref.ID of ref.Scope when its version is
// ref.Version. It returns ErrNotFound for an unknown access limit and
// ErrConflict for another version.
func (s *ConfigService) DeleteAccessLimit(ctx context.Context, ref ObjectRef, e audit.Entry) error {
	return s.deleteObject(ctx, ref, e, deleteSpec{
		segment: "access-limits", action: writeDeleteAccessLimit, noun: "access limit",
		changes: deleteChanges("access-limit/"+string(ref.ID), ref.Version),
		remove: func(fence namespace.Fence, entry audit.Entry) error {
			return s.store.AccessLimits().Delete(ctx, ref, fence, entry)
		},
	})
}

// deleteSpec says how deleteObject removes one kind of object.
type deleteSpec struct {
	// segment is the path segment of the kind in the object of the entry.
	segment string
	action  auditWrite
	noun    string
	changes []audit.Change
	remove  func(namespace.Fence, audit.Entry) error
}

// deleteObject completes the audit entry of the delete of ref and removes the
// object with spec.remove, in the namespace of the scope of ref.
func (s *ConfigService) deleteObject(ctx context.Context, ref ObjectRef, e audit.Entry, spec deleteSpec) error {
	if err := requireScope(ref.Scope, useWrite); err != nil {
		return err
	}

	object := ref.Scope.Key() + "/" + spec.segment + "/" + string(ref.ID)

	fence, entry, err := s.prepare(ctx, ref.Scope, e, object, spec.action)
	if err != nil {
		return err
	}

	entry.Changes = spec.changes

	if err := spec.remove(fence, entry); err != nil {
		return fmt.Errorf("delete the %s: %w", spec.noun, err)
	}

	return nil
}

// checkGate type-checks g against the fact schema of its decision point, and
// returns g with the engine and the schema that it passed.
func (s *ConfigService) checkGate(ctx context.Context, g Gate) (Gate, error) {
	version := saveSchema(&g)

	reads, err := s.checkGateReads(ctx, version, gatePolicy(&g))
	if err != nil {
		return Gate{}, err
	}

	g.CheckedWith = CheckedWith{Engine: s.engine.Version(), Schema: version}
	// The caller never sets these two. The state is computed at load, and the
	// reads come from the policy.
	g.State = ""
	g.Reads = reads

	return g, nil
}

// saveSchema returns the version of the fact schema against which a save checks g.
func saveSchema(g *Gate) SchemaVersion {
	return SchemaVersion{Subject: string(g.DecisionPoint), Major: 1, Minor: 0}
}

// checkPolicy asks the engine to check p, and returns a *CheckError for a
// diagnostic. It fails closed: no engine, or an engine that does not answer,
// is ErrUnavailable.
func (s *ConfigService) checkPolicy(ctx context.Context, schema Schema, p Policy) error {
	if s.engine == nil {
		return fmt.Errorf("%w: this server has no policy engine to check %s", ErrUnavailable, p.ID)
	}

	// The membership test of an access limit is checked before the policy
	// check, so that the text of a limit whose group guard cannot read it
	// gets the code of that rule and not the diagnostic of the policy check.
	if p.Kind == PolicyLimit {
		if err := s.engine.CheckLimitMembership(ctx, p.Text); err != nil {
			return fmt.Errorf("check %s: %w", p.ID, err)
		}
	}

	diags, err := s.engine.Check(ctx, schema, []Policy{p})
	if err != nil {
		return fmt.Errorf("check %s: %w", p.ID, err)
	}

	if len(diags) > 0 {
		for i := range diags {
			diags[i].Message = cleanText(diags[i].Message)
		}

		return &CheckError{Diagnostics: diags}
	}

	return nil
}

// accessLimitPolicy returns the policy that the engine takes for l.
func accessLimitPolicy(l AccessLimit) Policy {
	return Policy{
		ID: l.PolicyID(), Version: l.Version, Kind: PolicyLimit, Point: "", Condition: "", Unless: "",
		Text: l.Policy,
	}
}

// validateGate checks the fields of g that the engine does not check.
func validateGate(g Gate) error {
	if _, err := ParseID(string(g.ID)); err != nil {
		return err
	}

	if _, err := ParseDecisionPoint(string(g.DecisionPoint)); err != nil {
		return err
	}

	if _, err := ParseOutcome(string(g.Outcome)); err != nil {
		return err
	}

	if err := g.Mode.validate(); err != nil {
		return err
	}

	if _, err := ParseOnError(string(g.OnError)); err != nil {
		return err
	}

	switch {
	case len(g.Condition) > MaxConditionBytes:
		return fmt.Errorf("%w: the condition is %d bytes, above %d", ErrLimit, len(g.Condition), MaxConditionBytes)
	case len(g.Unless) > MaxConditionBytes:
		return fmt.Errorf("%w: unless is %d bytes, above %d", ErrLimit, len(g.Unless), MaxConditionBytes)
	case len(g.Message) > MaxMessageBytes:
		return fmt.Errorf("%w: the message is %d bytes, above %d", ErrInvalid, len(g.Message), MaxMessageBytes)
	case strings.TrimSpace(g.Message) == "":
		return fmt.Errorf("%w: the gate needs a message", ErrInvalid)
	default:
		return nil
	}
}

// validateAccessLimit checks the fields of l that the engine does not check.
func validateAccessLimit(l AccessLimit) error {
	if _, err := ParseID(string(l.ID)); err != nil {
		return err
	}

	switch {
	case strings.TrimSpace(l.Policy) == "":
		return fmt.Errorf("%w: the access limit needs a policy", ErrInvalid)
	case len(l.Policy) > MaxConditionBytes:
		return fmt.Errorf("%w: the policy is %d bytes, above %d", ErrLimit, len(l.Policy), MaxConditionBytes)
	default:
		return nil
	}
}

// validateReason checks the reason of a write that makes a final gate weaker.
// The audit entry shows the reason in one line, so the reason holds no hidden
// character except the tab. A reason with the character U+FFFD comes from text
// that is not valid, so it is refused too.
func validateReason(reason string) error {
	if len(reason) > MaxReasonBytes {
		return fmt.Errorf("%w: the reason is %d bytes, above %d", ErrInvalid, len(reason), MaxReasonBytes)
	}

	if hasControl(strings.ReplaceAll(reason, "\t", " ")) {
		return fmt.Errorf("%w: the reason holds a hidden character, for example a control character or a line break",
			ErrInvalid)
	}

	return nil
}

// withReason adds the reason to the changes of an entry. The store reads it
// with Reason.
// The limits of the held locks that the entry of a gate save names. The
// caller names each lock in one line; a list over a limit is refused, never
// cut, so that the entry never hides a lock that the save accepted.
const (
	// MaxHeldLocks is the most held locks that one gate save names.
	MaxHeldLocks = 1000
	// MaxHeldLockBytes is the largest size of the line of one held lock.
	MaxHeldLockBytes = 512
)

// validateHeldLocks checks the lines of the held locks that a gate save
// accepts. It returns ErrInvalid for an empty line, a line above
// MaxHeldLockBytes or with a control character, and ErrLimit above
// MaxHeldLocks.
func validateHeldLocks(locks []string) error {
	if len(locks) > MaxHeldLocks {
		return fmt.Errorf("%w: the save names more than %d held locks", ErrLimit, MaxHeldLocks)
	}

	for _, l := range locks {
		if l == "" || len(l) > MaxHeldLockBytes || hasControl(l) {
			return fmt.Errorf("%w: a held lock of the save is not one line of at most %d bytes",
				ErrInvalid, MaxHeldLockBytes)
		}
	}

	return nil
}

// HeldLockChanges returns the changes that name the held locks that a save of
// the gate id accepts, one line for each lock: the count, and the lines in one
// value with a line break between two lines. It returns nil for no lock. The
// caller of PutGate puts them in the changes of its entry.
func HeldLockChanges(id ID, locks []string) []audit.Change {
	if len(locks) == 0 {
		return nil
	}

	return []audit.Change{
		{Key: heldLocksCountKey(id), Old: nil, New: strconv.Itoa(len(locks)), Layer: "", TakesEffect: ""},
		{Key: heldLocksKey(id), Old: nil, New: strings.Join(locks, "\n"), Layer: "", TakesEffect: ""},
	}
}

func heldLocksCountKey(id ID) string { return "gate/" + string(id) + ".heldLocks.count" }

func heldLocksKey(id ID) string { return "gate/" + string(id) + ".heldLocks" }

// acceptedHeldLocks returns the changes of the held locks in changes, the
// changes of the entry of a caller of PutGate. It returns ErrInvalid for any
// other change, for a count that is not the count of the lines, and for a
// line that validateHeldLocks refuses. The caller cannot put another change
// in the entry of the service.
func acceptedHeldLocks(id ID, changes []audit.Change) ([]audit.Change, error) {
	if len(changes) == 0 {
		return nil, nil
	}

	if len(changes) != 2 || changes[0].Key != heldLocksCountKey(id) || changes[1].Key != heldLocksKey(id) {
		return nil, fmt.Errorf("%w: the entry of a gate save holds only the held locks of the gate", ErrInvalid)
	}

	for _, c := range changes {
		if c.Old != nil || c.Layer != "" || c.TakesEffect != "" {
			return nil, fmt.Errorf("%w: a change of the held locks holds only a new value", ErrInvalid)
		}
	}

	lines := strings.Split(changes[1].New, "\n")
	if err := validateHeldLocks(lines); err != nil {
		return nil, err
	}

	if changes[0].New != strconv.Itoa(len(lines)) {
		return nil, fmt.Errorf("%w: the count of the held locks is not the count of the lines", ErrInvalid)
	}

	return HeldLockChanges(id, lines), nil
}

func withReason(changes []audit.Change, reason string) []audit.Change {
	if reason == "" {
		return changes
	}

	return append(changes, audit.Change{Key: ReasonKey, Old: nil, New: reason, Layer: "", TakesEffect: ""})
}
