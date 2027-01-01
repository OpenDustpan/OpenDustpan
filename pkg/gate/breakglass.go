package gate

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// BreakGlassPassWindow is the time that a break-glass pass stays valid
	// after its issue.
	BreakGlassPassWindow = 15 * time.Minute

	// BreakGlassRecordWindow is the time after a refusal in which its decision
	// record can give a break-glass pass.
	BreakGlassRecordWindow = 24 * time.Hour
	// BreakGlassClockTolerance is how far the time of a decision record can be
	// after the time of the issue, for two servers with different clocks.
	BreakGlassClockTolerance = 5 * time.Minute

	// breakGlassReasonMax is the longest reason of a pass, in characters.
	breakGlassReasonMax = 500

	// breakGlassIDMax is the longest stable ID of a holder or a unit, in
	// bytes.
	breakGlassIDMax = 128

	// passPrefix starts every break-glass pass ID.
	passPrefix = "bgp-"

	// passIDLength is the length of the random part of a pass ID.
	passIDLength = 20

	// BreakGateErrorAction is the action of a break-glass for the gates in
	// error of a change in a namespace. The audit entries of the issue and
	// of the use of a pass name it.
	BreakGateErrorAction = string(identity.ActionNamespaceBreakGateError)
)

// NewPassID returns a new random pass ID: "bgp-" and 20 lowercase letters
// and digits. The header X-Dustpan-Break-Glass-Pass carries it.
func NewPassID() string {
	return ident.NewID(passPrefix)
}

// CheckPassID returns nil when s is a pass ID, and an error that wraps
// ErrInvalid otherwise. It checks the text by allowlist and never changes it.
func CheckPassID(s string) error {
	rest, ok := strings.CutPrefix(s, passPrefix)
	if !ok || len(rest) != passIDLength {
		return fmt.Errorf("%w: a break-glass pass ID is %q and %d lowercase letters and digits",
			ErrInvalid, passPrefix, passIDLength)
	}

	for _, c := range []byte(rest) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return fmt.Errorf("%w: a break-glass pass ID is %q and %d lowercase letters and digits",
				ErrInvalid, passPrefix, passIDLength)
		}
	}

	return nil
}

// BreakGlassKey is the tuple that a pass is for: the stable ID of the holder,
// the namespace and the stable ID of the unit, and the operation kind. A
// store matches the whole tuple. It never matches a name or a prefix.
type BreakGlassKey struct {
	Holder    string
	Namespace namespace.Name
	UnitID    string
	Kind      OperationKind
}

// BreakGlassPass is a pass that lets one write through a gate in error. Only
// NewBreakGlassPass and LoadBreakGlassPass make a valid pass, because the
// fields are unexported.
type BreakGlassPass struct {
	id       string
	reason   string
	key      BreakGlassKey
	record   RecordID
	issuedAt time.Time
	// finalGates is true for a pass that also passes a final gate of the
	// installation in error.
	finalGates bool
	// unanswered is true for a pass that also passes a gate that nobody
	// evaluated.
	unanswered bool
}

// NewBreakGlassPass returns a new pass with a new ID, for key, that names the
// decision record that the break-glass passes, issued at at. It returns an
// error that wraps ErrInvalid when the reason is empty, longer than 500
// characters or holds a control character, when NewBreakGlassKey would refuse
// the key, when the record ID is not valid, or when at is the zero time.
func NewBreakGlassPass(reason string, key BreakGlassKey, record RecordID, at time.Time) (BreakGlassPass, error) {
	return LoadBreakGlassPass(NewPassID(), reason, key, record, at)
}

// LoadBreakGlassPass returns the pass id of stored fields. It checks each
// field as NewBreakGlassPass does, and returns an error that wraps ErrInvalid
// for a field that is not valid, so that a changed row never becomes a pass.
func LoadBreakGlassPass(id, reason string, key BreakGlassKey, record RecordID, at time.Time) (BreakGlassPass, error) {
	if err := CheckPassID(id); err != nil {
		return BreakGlassPass{}, err
	}

	if err := checkBreakGlassKey(key); err != nil {
		return BreakGlassPass{}, err
	}

	if err := checkBreakGlassText("the reason", reason, breakGlassReasonMax); err != nil {
		return BreakGlassPass{}, err
	}

	if _, err := ParseRecordID(string(record)); err != nil {
		return BreakGlassPass{}, fmt.Errorf("%w: a break-glass pass names the record that it passes", err)
	}

	if at.IsZero() {
		return BreakGlassPass{}, fmt.Errorf("%w: a break-glass pass needs the time of its issue", ErrInvalid)
	}

	return BreakGlassPass{
		id: id, reason: reason, key: key, record: record, issuedAt: at, finalGates: false,
		unanswered: false,
	}, nil
}

// WithFinalGates returns a copy of p that also passes a final gate of the
// installation in error. The issue calls it only for a person who holds
// installation:break-gate-error. A pass without it never passes such a gate.
func (p BreakGlassPass) WithFinalGates() BreakGlassPass {
	p.finalGates = true

	return p
}

// WithUnansweredGates returns a copy of p that also passes a gate that nobody
// evaluated, because the engine did not answer. The issue calls it only for a
// write that such a gate refused. So a pass for one gate with a broken text
// never passes every gate when the engine stops before its use.
func (p BreakGlassPass) WithUnansweredGates() BreakGlassPass {
	p.unanswered = true

	return p
}

// NewBreakGlassKey returns the key of holder, the stable ID of unit and kind.
// It returns an error that wraps ErrInvalid when the kind is not an
// operation kind, when the holder is not the stable ID of a principal, or
// when unit is not a unit reference with a stable ID.
func NewBreakGlassKey(holder string, unit identity.Object, kind OperationKind) (BreakGlassKey, error) {
	if !unit.IsUnit() || unit.UnitID() == "" {
		return BreakGlassKey{}, fmt.Errorf("%w: a break-glass pass names a unit by its stable ID", ErrInvalid)
	}

	key := BreakGlassKey{Holder: holder, Namespace: unit.Namespace(), UnitID: unit.UnitID(), Kind: kind}
	if err := checkBreakGlassKey(key); err != nil {
		return BreakGlassKey{}, err
	}

	return key, nil
}

// checkBreakGlassKey refuses a key whose kind is not an operation kind, whose
// holder is not the stable ID of a principal, whose namespace is not a
// namespace name, or whose unit ID is not a stable ID.
func checkBreakGlassKey(k BreakGlassKey) error {
	if !validOperationKind(k.Kind) {
		return fmt.Errorf("%w: %q is not an operation kind", ErrInvalid, string(k.Kind))
	}

	if !strings.HasPrefix(k.Holder, ident.PrincipalPrefix) || !ident.Valid(k.Holder, breakGlassIDMax) {
		return fmt.Errorf("%w: the holder of a break-glass pass is the stable ID of a principal", ErrInvalid)
	}

	if _, err := namespace.ParseName(k.Namespace.String()); err != nil || k.Namespace == audit.ServerScope {
		return fmt.Errorf("%w: a break-glass pass names the namespace of its unit", ErrInvalid)
	}

	if !ident.Valid(k.UnitID, breakGlassIDMax) {
		return fmt.Errorf("%w: a break-glass pass names a unit by its stable ID", ErrInvalid)
	}

	return nil
}

// CheckBreakGlassReason returns nil for a reason that a pass can hold: 1 to 500
// characters of valid UTF-8 with no control or hidden character. It returns an
// error that wraps ErrInvalid otherwise.
func CheckBreakGlassReason(reason string) error {
	return checkBreakGlassText("the reason", reason, breakGlassReasonMax)
}

// checkBreakGlassText refuses an empty text, a text of more than max
// characters and a text with a control character.
func checkBreakGlassText(what, s string, limit int) error {
	if s == "" {
		return fmt.Errorf("%w: %s of a break-glass pass is empty", ErrInvalid, what)
	}

	if utf8.RuneCountInString(s) > limit {
		return fmt.Errorf("%w: %s of a break-glass pass is longer than %d characters", ErrInvalid, what, limit)
	}

	if !utf8.ValidString(s) {
		return fmt.Errorf("%w: %s of a break-glass pass is not valid UTF-8", ErrInvalid, what)
	}

	if ident.HasHidden(s) {
		return fmt.Errorf("%w: %s of a break-glass pass holds a control or hidden character", ErrInvalid, what)
	}

	return nil
}

// validOperationKind is true for each operation kind that a change can carry.
func validOperationKind(k OperationKind) bool {
	switch k {
	case OperationApply, OperationDestroy, OperationRefresh, OperationImport, OperationLock, OperationRollback,
		OperationForceWrite, OperationStateImport, OperationRename, OperationDelete, OperationUnlock,
		OperationUnlockedWrite:
		return true
	default:
		return false
	}
}

// FinalGates is true when the pass also passes a final gate of the
// installation in error.
func (p BreakGlassPass) FinalGates() bool { return p.finalGates }

// UnansweredGates is true when the pass also passes a gate that nobody
// evaluated.
func (p BreakGlassPass) UnansweredGates() bool { return p.unanswered }

// ID returns the ID of the pass.
func (p BreakGlassPass) ID() string { return p.id }

// Key returns the tuple that the pass is for.
func (p BreakGlassPass) Key() BreakGlassKey { return p.key }

// Record returns the ID of the decision record that the break-glass passed.
func (p BreakGlassPass) Record() RecordID { return p.record }

// Reason returns the reason of the pass.
func (p BreakGlassPass) Reason() string { return p.reason }

// IssuedAt returns the time of the issue.
func (p BreakGlassPass) IssuedAt() time.Time { return p.issuedAt }

// ExpiresAt returns the end of the window of the pass.
func (p BreakGlassPass) ExpiresAt() time.Time { return p.issuedAt.Add(BreakGlassPassWindow) }

// ValidAt is true when at is not before the issue and is before the end of
// the window.
func (p BreakGlassPass) ValidAt(at time.Time) bool {
	return !at.Before(p.issuedAt) && at.Before(p.ExpiresAt())
}

// Valid is true for a pass that NewBreakGlassPass or LoadBreakGlassPass made.
func (p BreakGlassPass) Valid() bool {
	return p.id != "" && p.key.Holder != "" && p.key.Namespace != "" && p.key.UnitID != "" && p.key.Kind != "" &&
		p.record != "" && p.reason != "" && !p.issuedAt.IsZero()
}

// BreakGlassUseEntry returns the audit entry of the use of the pass that rec
// names, by the write of rec with key: the kind override, the action of a
// break-glass, the unit of the record, and the changes pass.id, record.id,
// operation.kind, gates, which names each gate in error that the pass let
// the write through, and gates.unanswered, which names each of them that nobody
// evaluated. A store appends it in the transaction of the use.
func BreakGlassUseEntry(rec Record, key BreakGlassKey) audit.Entry {
	object := ""
	if len(rec.Units) > 0 {
		object = rec.Units[0].Unit.String()
	}

	return audit.Entry{
		At: rec.At, Namespace: rec.Namespace, Subject: rec.Subject, IDPSubject: "", TokenID: "",
		Action: BreakGateErrorAction, Object: object, Version: "", ValuePath: "", ValueCount: nil,
		Changes: []audit.Change{
			{Key: "pass.id", Old: nil, New: rec.BreakGlass, Layer: "", TakesEffect: ""},
			{Key: "record.id", Old: nil, New: string(rec.ID), Layer: "", TakesEffect: ""},
			{Key: "operation.kind", Old: nil, New: string(key.Kind), Layer: "", TakesEffect: ""},
			{Key: changeKeyGates, Old: nil, New: gateList(rec.GatesInError()), Layer: "", TakesEffect: ""},
			{Key: changeKeyUnanswered, Old: nil, New: gateList(rec.UnansweredGates()), Layer: "", TakesEffect: ""},
		},
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindOverride,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: key.UnitID, PrevHash: "", Hash: "",
		Sequence: 0, FenceVersion: 0, PrincipalKind: audit.PrincipalKindPerson, JobID: "", Reason: "",
		Origin: nil,
	}
}

// BreakGlassIssueEntry returns the audit entry of the issue of p for the
// refused write of rec. e holds the facts of the request: the time, the
// subject, the client and the channel. The entry has the kind override, the
// reason of p, and the changes pass.id, record.id, operation.kind,
// pass.expiresAt, pass.finalGates, pass.unansweredGates, gates, which names each gate in error of
// rec, and gates.unanswered, which names each of them that nobody evaluated.
func BreakGlassIssueEntry(e audit.Entry, p BreakGlassPass, rec Record) audit.Entry {
	e.Namespace = p.key.Namespace
	e.Action = BreakGateErrorAction
	e.Object = ""
	e.ObjectID = p.key.UnitID
	e.Kind = audit.KindOverride
	e.Outcome = audit.OutcomeSuccess
	e.Reason = p.reason
	e.Changes = []audit.Change{
		{Key: "pass.id", Old: nil, New: p.id, Layer: "", TakesEffect: ""},
		{Key: "record.id", Old: nil, New: string(p.record), Layer: "", TakesEffect: ""},
		{Key: "operation.kind", Old: nil, New: string(p.key.Kind), Layer: "", TakesEffect: ""},
		{Key: "pass.expiresAt", Old: nil, New: p.ExpiresAt().UTC().Format(time.RFC3339), Layer: "", TakesEffect: ""},
		{Key: "pass.finalGates", Old: nil, New: strconv.FormatBool(p.finalGates), Layer: "", TakesEffect: ""},
		{Key: "pass.unansweredGates", Old: nil, New: strconv.FormatBool(p.unanswered), Layer: "", TakesEffect: ""},
		{Key: changeKeyGates, Old: nil, New: gateList(rec.GatesInError()), Layer: "", TakesEffect: ""},
		{Key: changeKeyUnanswered, Old: nil, New: gateList(rec.UnansweredGates()), Layer: "", TakesEffect: ""},
	}

	if len(rec.Units) > 0 {
		e.Object = rec.Units[0].Unit.String()
	}

	return e
}

// changeKeyGates is the key of the audit change that lists the gates in error.
const changeKeyGates = "gates"

// changeKeyUnanswered is the key of the audit change that lists the gates in
// error that nobody evaluated.
const changeKeyUnanswered = "gates.unanswered"

// gateList returns the policy ID of each gate, one on each line. A gate of
// two units is in the list once.
func gateList(gates []PolicyResult) string {
	ids := make([]string, 0, len(gates))

	for i := range gates {
		ids = append(ids, gates[i].Policy.String())
	}

	slices.Sort(ids)

	return strings.Join(slices.Compact(ids), "\n")
}

// CheckBreakGlassRecordAge returns ErrRecordTooOld when the refusal of rec is
// more than BreakGlassRecordWindow before at, the time of the issue of a pass,
// or more than BreakGlassClockTolerance after it. Without the second limit, a
// record with a time in the future gives a pass for longer than the window.
func CheckBreakGlassRecordAge(rec Record, at time.Time) error {
	if age := at.Sub(rec.At); age > BreakGlassRecordWindow || age < -BreakGlassClockTolerance {
		return fmt.Errorf("%w: the record %s is of %s", ErrRecordTooOld, rec.ID, rec.At.UTC().Format(time.RFC3339))
	}

	return nil
}

// BreakGlassStore keeps the passes of break-glass for gates in error.
//
// A store matches the whole key and never a name or a prefix. A pass is used
// once. Each method returns ErrUnavailable when the store does not answer, and
// its other errors wrapped.
type BreakGlassStore interface {
	// IssueBreakGlassPass keeps pass and appends e in one transaction that
	// checks fence, the fence of the namespace of the pass. In the same
	// transaction it reads the decision record of the pass, and it makes one
	// pass at most for each record: of any number of concurrent calls for one
	// record, exactly one keeps a pass. It returns ErrNotFound when the
	// namespace has no such record, ErrRecordTooOld as
	// CheckBreakGlassRecordAge does, ErrPassIssued for a record that has a
	// pass, also a used or an expired one, ErrInvalid for a pass that
	// NewBreakGlassPass did not make and for an entry or a fence of another
	// namespace, ErrConflict for a used ID, and the fence errors of Objects.
	// A failed call keeps nothing and appends nothing. When ctx carries an
	// idempotency.Completion, the last step of the transaction finishes it
	// with pass.
	IssueBreakGlassPass(ctx context.Context, pass BreakGlassPass, fence namespace.Fence, e audit.Entry) error
	// UseBreakGlassPass uses the pass that rec.BreakGlass names, for the
	// write of rec with key, in one transaction that checks fence. The pass
	// must be unused, of the whole key, and valid at rec.At. In the same
	// transaction, it calls check with the pass, marks the pass used, stores
	// rec and appends BreakGlassUseEntry(rec, key), and it returns the pass.
	// Of any number of concurrent calls for one pass, exactly one returns a
	// pass. It returns ErrNotFound when no such pass exists. The error is the
	// same for a missing, a used, an expired and a foreign pass, so that a
	// caller learns nothing about the passes of others. It returns
	// ErrInvalid for a pass ID that is not valid, for a nil check, and for a
	// record of another namespace than key. An error of check, of the record
	// or of the entry rolls the transaction back: the pass stays unused and
	// nothing is stored.
	UseBreakGlassPass(
		ctx context.Context, key BreakGlassKey, rec Record, fence namespace.Fence, check func(BreakGlassPass) error,
	) (BreakGlassPass, error)
}

// unwiredBreakGlassStore is the BreakGlassStore of a Service that has none.
// It grants no pass and uses none, so a break-glass fails closed.
type unwiredBreakGlassStore struct{}

var errBreakGlassUnwired = fmt.Errorf("%w: no store keeps break-glass passes in this version", ErrUnavailable)

func (unwiredBreakGlassStore) IssueBreakGlassPass(context.Context, BreakGlassPass, namespace.Fence, audit.Entry) error {
	return errBreakGlassUnwired
}

func (unwiredBreakGlassStore) UseBreakGlassPass(
	context.Context, BreakGlassKey, Record, namespace.Fence, func(BreakGlassPass) error,
) (BreakGlassPass, error) {
	return BreakGlassPass{}, errBreakGlassUnwired
}

// noBreakGlassKey is the key that a function returns with an error, or when a
// change sets no break-glass.
func noBreakGlassKey() BreakGlassKey {
	return BreakGlassKey{Holder: "", Namespace: "", UnitID: "", Kind: ""}
}
