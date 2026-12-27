package selfservicestore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/policy"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrCorruptRequest reports a stored request or revision that does not pass
// its checks. The adapters do not serve such a row.
var ErrCorruptRequest = errors.New("stored self-service request is not valid")

// The limits of the text of a request row and of a revision row.
const (
	// maxTextBytes is the longest value of a column that holds plain text.
	maxTextBytes = selfservice.MaxReasonBytes
	// maxHomeBytes is the longest JSON of a home.
	maxHomeBytes = 16 << 10
	// maxScopesBytes is the longest JSON of the quota scopes.
	maxScopesBytes = 64 << 10
	// maxRecordBytes is the longest JSON of the record of a revision.
	maxRecordBytes = 1 << 20
	// appliedRecordBytes is the room for how a revision was applied: each text
	// of selfservice.AppliedFacts at its limit, with each byte escaped as six,
	// and the names of the fields.
	appliedRecordBytes = 12 << 10
	// submitRecordBytes is the longest record of a submit. The rest is room for
	// the failures of the end of the revision, also of an end by a restore, and
	// for how it was applied.
	// Without it, a revision with a record at the limit could never end, and
	// it would fail the restore of the installation.
	submitRecordBytes = maxRecordBytes - selfservice.MaxFailuresBytes - appliedRecordBytes
)

// RequestRow is one row of the table of requests. Namespace is the name of the
// namespace of the row. UnitCurrentName is the name of the unit in the
// inventory, or empty when the inventory has no such unit: it is no column of
// the table. UnitRevision is the last revision that got the unit or took it over, or 0 for a
// request with no unit. It tells a unit that someone deleted during a create from
// a unit of the time before.
type RequestRow struct {
	Namespace       string
	ID              string
	Blueprint       string
	Name            string
	HomeJSON        string
	Ensure          string
	UnitName        string
	UnitTool        string
	UnitID          string
	UnitCurrentName string
	UnitRevision    int64
	QuotaScopesJSON string
	LastRevision    int64
	AppliedRevision int64
	Version         int64
	CreatedAtMs     int64
	UpdatedAtMs     int64
}

// RevisionRow is one row of the table of revisions. Namespace, Blueprint and
// Name are the reference of its request: they are no columns of the table.
type RevisionRow struct {
	Namespace        string
	Blueprint        string
	Name             string
	RequestID        string
	Origin           string
	State            string
	Operation        string
	GitCommit        string
	JobID            string
	SubmittedBy      string
	Agent            string
	Reason           string
	ReservationID    string
	KeyID            string
	DocumentJSON     string
	RecordJSON       string
	Number           int64
	BlueprintVersion int64
	JobVersion       int64
	DeadlineAtMs     int64
	CreatedAtMs      int64
	UpdatedAtMs      int64
}

// key returns the revision key of r, as selfservice.Revision.Key does.
func (r *RevisionRow) key() string {
	var rev selfservice.Revision

	rev.Request, rev.Number, rev.KeyID = selfservice.RequestID(r.RequestID), int(r.Number), r.KeyID

	return rev.Key()
}

// revisionRecord is the JSON of the record of a revision: what the checks
// decided and saw. A quota key has no namespace and no blueprint, because both
// are the ones of the request. So a row cannot name the key of another
// namespace.
type revisionRecord struct {
	BreakGlass *recordBreakGlass `json:"breakGlass,omitempty"`
	Applied    *recordApplied    `json:"applied,omitempty"`
	// ApplyCause says why the facts could not be recorded. Then Applied has at
	// most the state version and the job, and is not there when it has none.
	ApplyCause selfservice.ApplyCause `json:"applyCause,omitempty"`
	Decision   policy.Combined        `json:"decision"`
	Decisions  []recordDecision       `json:"decisions,omitempty"`
	Failures   []selfservice.Failure  `json:"failures,omitempty"`
	Usage      []recordUsage          `json:"usage,omitempty"`
}

type recordBreakGlass struct {
	Reason string `json:"reason"`
	Freeze string `json:"freeze"`
}

// recordApplied is the JSON of selfservice.AppliedFacts. The origin is not in
// it: a reader gets it from the credential.
type recordApplied struct {
	Version       string              `json:"version,omitempty"`
	Subject       string              `json:"subject,omitempty"`
	PrincipalKind identity.Kind       `json:"principalKind,omitempty"`
	Credential    identity.Credential `json:"credential,omitempty"`
	TokenID       string              `json:"tokenID,omitempty"`
	Bootstrap     bool                `json:"bootstrap,omitempty"`
	Job           job.ID              `json:"job,omitempty"`
	NoWrite       bool                `json:"noWrite,omitempty"`
}

type recordDecision struct {
	Point       selfservice.RecheckPoint `json:"point"`
	InputDigest string                   `json:"inputDigest"`
	Decision    policy.Decision          `json:"decision"`
}

type recordUsage struct {
	Kind     quota.Kind `json:"kind"`
	Scope    string     `json:"scope"`
	Settled  int        `json:"settled"`
	Reserved int        `json:"reserved"`
	Requests int        `json:"requests"`
}

// Request returns the request that r holds, or ErrCorruptRequest for a row
// that does not pass its checks.
func Request(r *RequestRow) (selfservice.Request, error) {
	req, err := requestOf(r)
	if err != nil {
		return selfservice.Request{}, fmt.Errorf("%w: request %q: %w", ErrCorruptRequest, r.ID, err)
	}

	return req, nil
}

// Revision returns the revision that r holds, or ErrCorruptRequest for a row
// that does not pass its checks.
func Revision(r *RevisionRow) (selfservice.Revision, error) {
	rev, err := revisionOf(r)
	if err != nil {
		return selfservice.Revision{}, fmt.Errorf("%w: revision %d of request %q: %w",
			ErrCorruptRequest, r.Number, r.RequestID, err)
	}

	return rev, nil
}

// requestOf checks r and returns its request. The writes call it too, so the
// store never writes a row that it does not read back.
func requestOf(r *RequestRow) (selfservice.Request, error) {
	ref := selfservice.RequestRef{Namespace: namespace.Name(r.Namespace), Blueprint: r.Blueprint, Name: r.Name}

	if err := checkRequestColumns(r, ref); err != nil {
		return selfservice.Request{}, err
	}

	var home selfservice.Home
	if err := decodeStrict(r.HomeJSON, maxHomeBytes, &home); err != nil {
		return selfservice.Request{}, fmt.Errorf("home: %w", err)
	}

	if err := home.Validate(); err != nil {
		return selfservice.Request{}, fmt.Errorf("home: %w", err)
	}

	keys, err := decodeScopes(ref, r.QuotaScopesJSON)
	if err != nil {
		return selfservice.Request{}, err
	}

	unit, err := unitOf(r)
	if err != nil {
		return selfservice.Request{}, err
	}

	return selfservice.Request{
		CreatedAt: codec.FromMillis(r.CreatedAtMs),
		UpdatedAt: codec.FromMillis(r.UpdatedAtMs),
		Unit:      unit,
		ID:        selfservice.RequestID(r.ID),
		Ref:       ref,
		Home:      home,
		Ensure:    selfservice.Ensure(r.Ensure),
		UnitName:  r.UnitName,
		QuotaKeys: keys,
		Last:      int(r.LastRevision),
		Applied:   int(r.AppliedRevision),
		Version:   r.Version,
	}, nil
}

func checkRequestColumns(r *RequestRow, ref selfservice.RequestRef) error {
	if err := checkRequestRef(ref); err != nil {
		return err
	}

	if err := checkRequestID(r.ID); err != nil {
		return err
	}

	switch {
	case r.Ensure != "" && r.Ensure != string(selfservice.EnsurePresent) &&
		r.Ensure != string(selfservice.EnsureAbsent):
		return fmt.Errorf("%w: ensure %q", selfservice.ErrInvalid, r.Ensure)
	case r.LastRevision < 1 || r.AppliedRevision < 0 || r.AppliedRevision > r.LastRevision:
		return fmt.Errorf("%w: last revision %d and applied revision %d",
			selfservice.ErrInvalid, r.LastRevision, r.AppliedRevision)
	case (r.AppliedRevision == 0) != (r.Ensure == ""):
		return fmt.Errorf("%w: applied revision %d with ensure %q",
			selfservice.ErrInvalid, r.AppliedRevision, r.Ensure)
	case r.Version < 1:
		return fmt.Errorf("%w: request version %d", selfservice.ErrInvalid, r.Version)
	default:
		return checkUnitRevision(r)
	}
}

// checkUnitRevision checks that a request with a unit names the revision that got
// it, and that a request with no unit names none.
//
// Defense in depth: the table has the same rule. This check does not rely on it,
// so that a row of a backup never names a revision that cannot exist.
func checkUnitRevision(r *RequestRow) error {
	if (r.UnitID == "") != (r.UnitRevision == 0) || r.UnitRevision < 0 || r.UnitRevision > r.LastRevision {
		return fmt.Errorf("%w: unit ID %q with the unit revision %d",
			selfservice.ErrInvalid, r.UnitID, r.UnitRevision)
	}

	return nil
}

func checkRequestRef(ref selfservice.RequestRef) error {
	if _, err := namespace.ParseName(ref.Namespace.String()); err != nil {
		return fmt.Errorf("%w: namespace %q", selfservice.ErrInvalid, ref.Namespace)
	}

	if !selfservice.ValidName(ref.Blueprint) || !selfservice.ValidName(ref.Name) {
		return fmt.Errorf("%w: request %q of blueprint %q", selfservice.ErrInvalid, ref.Name, ref.Blueprint)
	}

	return nil
}

func checkRequestID(id string) error {
	rest, ok := strings.CutPrefix(id, selfservice.RequestIDPrefix)
	if !ok || !requestIDText(rest) {
		return fmt.Errorf("%w: request ID %q", selfservice.ErrInvalid, id)
	}

	return nil
}

// maxRequestIDBytes is the longest text after the prefix of a request ID.
const maxRequestIDBytes = 64

// requestIDText reports whether s is 1 to maxRequestIDBytes lowercase
// letters and digits. A slash divides the parts of a revision key, so no part
// holds one.
func requestIDText(s string) bool {
	if s == "" || len(s) > maxRequestIDBytes {
		return false
	}

	for i := range len(s) {
		if (s[i] < 'a' || s[i] > 'z') && (s[i] < '0' || s[i] > '9') {
			return false
		}
	}

	return true
}

// unitOf returns the reference to the unit of r, or the zero value before the
// unit exists. The unit ID is the reference. The name is the one of the
// inventory, or the name at the create when the inventory has no such unit.
func unitOf(r *RequestRow) (identity.Object, error) {
	if (r.UnitTool == "") != (r.UnitID == "") {
		return identity.Object{}, fmt.Errorf("%w: unit ID %q with the tool %q",
			selfservice.ErrInvalid, r.UnitID, r.UnitTool)
	}

	if err := checkText("unit ID", r.UnitID); err != nil {
		return identity.Object{}, err
	}

	// The computed name has the form of a unit name also before the unit
	// exists. The tool decides nothing about the form.
	tool := r.UnitTool
	if tool == "" {
		tool = "unit"
	}

	u, err := identity.UnitObject(tool, namespace.Name(r.Namespace), r.UnitName)
	if err != nil {
		return identity.Object{}, fmt.Errorf("%w: unit name: %w", selfservice.ErrInvalid, err)
	}

	if r.UnitID == "" {
		return identity.Object{}, nil
	}

	if r.UnitCurrentName != "" {
		u, err = identity.UnitObject(tool, namespace.Name(r.Namespace), r.UnitCurrentName)
		if err != nil {
			return identity.Object{}, fmt.Errorf("%w: current unit name: %w", selfservice.ErrInvalid, err)
		}
	}

	return u.WithUnitID(r.UnitID), nil
}

// revisionOf checks r and returns its revision, as requestOf does for a
// request.
func revisionOf(r *RevisionRow) (selfservice.Revision, error) {
	ref := selfservice.RequestRef{Namespace: namespace.Name(r.Namespace), Blueprint: r.Blueprint, Name: r.Name}

	if err := checkRequestID(r.RequestID); err != nil {
		return selfservice.Revision{}, err
	}

	if err := checkRevisionColumns(r); err != nil {
		return selfservice.Revision{}, err
	}

	doc, err := selfservice.ParseDocument([]byte(r.DocumentJSON))
	if err != nil {
		return selfservice.Revision{}, fmt.Errorf("document: %w", err)
	}

	if doc.Ref() != ref || int64(doc.Blueprint.Version) != r.BlueprintVersion {
		return selfservice.Revision{}, fmt.Errorf(
			"%w: the document names %s at version %d, the revision is of %s at %d",
			selfservice.ErrInvalid,
			doc.Ref(),
			doc.Blueprint.Version,
			ref,
			r.BlueprintVersion,
		)
	}

	rev := selfservice.Revision{
		CreatedAt:        codec.FromMillis(r.CreatedAtMs),
		UpdatedAt:        codec.FromMillis(r.UpdatedAtMs),
		BreakGlass:       nil,
		Request:          selfservice.RequestID(r.RequestID),
		Origin:           selfservice.Origin(r.Origin),
		State:            selfservice.RevisionState(r.State),
		Operation:        selfservice.Operation(r.Operation),
		Job:              job.ID(r.JobID),
		JobVersion:       r.JobVersion,
		Commit:           r.GitCommit,
		Reason:           r.Reason,
		SubmittedBy:      r.SubmittedBy,
		Agent:            r.Agent,
		Reservation:      quota.ReservationID(r.ReservationID),
		KeyID:            r.KeyID,
		Deadline:         codec.FromMillis(r.DeadlineAtMs),
		Document:         doc,
		Decision:         policy.Combined{Effect: "", Reasons: nil, Approvals: nil},
		Decisions:        nil,
		Applied:          nil,
		Failures:         nil,
		Usage:            nil,
		Number:           int(r.Number),
		BlueprintVersion: int(r.BlueprintVersion),
	}

	if err := decodeRecord(ref, r.RecordJSON, &rev); err != nil {
		return selfservice.Revision{}, err
	}

	// Defense in depth: the change checks these facts before it writes them.
	// This check does not rely on it, so no damaged row and no staged backup
	// shows an applied revision that does not say how it was applied.
	if err := selfservice.CheckApplied(rev.State, rev.Job, rev.Applied); err != nil {
		return selfservice.Revision{}, err
	}

	return rev, nil
}

func checkRevisionColumns(r *RevisionRow) error {
	switch {
	case !selfservice.RevisionState(r.State).Valid():
		return fmt.Errorf("%w: revision state %q", selfservice.ErrInvalid, r.State)
	case !validOperation(selfservice.Operation(r.Operation)):
		return fmt.Errorf("%w: operation %q", selfservice.ErrInvalid, r.Operation)
	case r.Origin != string(selfservice.OriginAPI) && r.Origin != string(selfservice.OriginGit):
		return fmt.Errorf("%w: origin %q", selfservice.ErrInvalid, r.Origin)
	case (r.Origin == string(selfservice.OriginGit)) != (r.GitCommit != ""):
		return fmt.Errorf("%w: commit %q with the origin %q", selfservice.ErrInvalid, r.GitCommit, r.Origin)
	case r.Number < 1 || r.BlueprintVersion < 1 || r.JobVersion < 0:
		return fmt.Errorf("%w: revision %d, blueprint version %d and job version %d",
			selfservice.ErrInvalid, r.Number, r.BlueprintVersion, r.JobVersion)
	case !requestIDText(r.KeyID):
		return fmt.Errorf("%w: key ID %q", selfservice.ErrInvalid, r.KeyID)
	case r.DeadlineAtMs <= 0:
		return fmt.Errorf("%w: a revision needs a deadline", selfservice.ErrInvalid)
	default:
		return checkRevisionTexts(r)
	}
}

func checkRevisionTexts(r *RevisionRow) error {
	for _, c := range []struct{ what, text string }{
		{"commit", r.GitCommit},
		{"job ID", r.JobID},
		{"submitter", r.SubmittedBy},
		{"agent", r.Agent},
		{"reason", r.Reason},
		{"reservation ID", r.ReservationID},
	} {
		if err := checkText(c.what, c.text); err != nil {
			return err
		}
	}

	return nil
}

func validOperation(op selfservice.Operation) bool {
	switch op {
	case selfservice.OperationCreate, selfservice.OperationUpdate, selfservice.OperationDestroy,
		selfservice.OperationNone:
		return true
	default:
		return false
	}
}

// checkText checks a value that a column holds as it is: UTF-8 with no NUL,
// which PostgreSQL refuses, and at most maxTextBytes.
func checkText(what, s string) error {
	if len(s) > maxTextBytes {
		return fmt.Errorf("%w: the %s has %d bytes, the limit is %d", selfservice.ErrLimit, what, len(s), maxTextBytes)
	}

	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return fmt.Errorf("%w: the %s is not text", selfservice.ErrInvalid, what)
	}

	return nil
}

// encodeScopes returns the JSON of the scopes of keys. Each key must count
// units of the blueprint of ref in its namespace.
func encodeScopes(ref selfservice.RequestRef, keys []quota.Key) (string, error) {
	scopes := make([]string, 0, len(keys))

	for _, k := range keys {
		if k.Namespace != ref.Namespace || k.Blueprint != ref.Blueprint || k.Kind != quota.KindUnits {
			return "", fmt.Errorf("%w: quota key %q of request %q", selfservice.ErrInvalid, k, ref)
		}

		if err := checkScope(k.Scope); err != nil {
			return "", err
		}

		scopes = append(scopes, k.Scope)
	}

	return encodeJSON("quota scopes", scopes, maxScopesBytes)
}

func decodeScopes(ref selfservice.RequestRef, doc string) ([]quota.Key, error) {
	var scopes []string
	if err := decodeStrict(doc, maxScopesBytes, &scopes); err != nil {
		return nil, fmt.Errorf("quota scopes: %w", err)
	}

	keys := make([]quota.Key, 0, len(scopes))

	for _, s := range scopes {
		if err := checkScope(s); err != nil {
			return nil, err
		}

		keys = append(keys, quota.Key{
			Namespace: ref.Namespace, Blueprint: ref.Blueprint, Kind: quota.KindUnits, Scope: s,
		})
	}

	return keys, nil
}

func checkScope(scope string) error {
	if scope == "" {
		return fmt.Errorf("%w: a quota key has no scope", selfservice.ErrInvalid)
	}

	return checkText("quota scope", scope)
}

// encodeRecord returns the JSON of the record of rev, a revision of ref, of at
// most limit bytes.
func encodeRecord(ref selfservice.RequestRef, rev *selfservice.Revision, limit int) (string, error) {
	rec := revisionRecord{
		BreakGlass: nil,
		Applied:    nil,
		ApplyCause: "",
		Decision:   rev.Decision,
		Decisions:  make([]recordDecision, 0, len(rev.Decisions)),
		Failures:   rev.Failures,
		Usage:      make([]recordUsage, 0, len(rev.Usage)),
	}

	if rev.BreakGlass != nil {
		rec.BreakGlass = &recordBreakGlass{Reason: rev.BreakGlass.Reason, Freeze: rev.BreakGlass.Freeze}
	}

	if rev.Applied != nil {
		rec.ApplyCause = rev.Applied.Cause()

		var none selfservice.AppliedFacts

		if facts := rev.Applied.Facts(); facts != none {
			rec.Applied = new(recordApplied(facts))
		}
	}

	for _, d := range rev.Decisions {
		rec.Decisions = append(rec.Decisions, recordDecision{
			Point: d.Point, InputDigest: d.InputDigest, Decision: d.Decision,
		})
	}

	for _, u := range rev.Usage {
		if u.Key.Namespace != ref.Namespace || u.Key.Blueprint != ref.Blueprint {
			return "", fmt.Errorf("%w: quota usage of the key %q of request %q", selfservice.ErrInvalid, u.Key, ref)
		}

		rec.Usage = append(rec.Usage, recordUsage{
			Kind: u.Key.Kind, Scope: u.Key.Scope, Settled: u.Settled, Reserved: u.Reserved, Requests: u.Requests,
		})
	}

	return encodeJSON("record", &rec, limit)
}

// decodeApplied reads how the revision was applied into rev. It leaves rev as it
// is for a record that does not say it.
func decodeApplied(rec *revisionRecord, rev *selfservice.Revision) error {
	var (
		none, facts selfservice.AppliedFacts
		err         error
	)

	if rec.Applied != nil {
		if facts = selfservice.AppliedFacts(*rec.Applied); facts == none {
			return fmt.Errorf("%w: a record with an apply that has no fact", selfservice.ErrInvalid)
		}
	}

	switch {
	case rec.ApplyCause != "":
		rev.Applied, err = selfservice.NewUnrecorded(rec.ApplyCause, facts)
	case rec.Applied != nil:
		rev.Applied, err = selfservice.StoredApplied(facts)
	default:
	}

	return err
}

// decodeRecord reads the record of a revision of ref into rev.
func decodeRecord(ref selfservice.RequestRef, doc string, rev *selfservice.Revision) error {
	var rec revisionRecord
	if err := decodeStrict(doc, maxRecordBytes, &rec); err != nil {
		return fmt.Errorf("record: %w", err)
	}

	if err := checkCombined(&rec.Decision); err != nil {
		return err
	}

	rev.Decision, rev.Failures = rec.Decision, rec.Failures

	if rec.BreakGlass != nil {
		rev.BreakGlass = &job.BreakGlass{Reason: rec.BreakGlass.Reason, Freeze: rec.BreakGlass.Freeze}
	}

	if err := decodeApplied(&rec, rev); err != nil {
		return err
	}

	for _, d := range rec.Decisions {
		if err := d.Decision.Validate(); err != nil {
			return fmt.Errorf("%w: a decision of the record: %w", selfservice.ErrInvalid, err)
		}

		rev.Decisions = append(rev.Decisions, selfservice.EngineDecision{
			Point: d.Point, Decision: d.Decision, InputDigest: d.InputDigest,
		})
	}

	for _, u := range rec.Usage {
		rev.Usage = append(rev.Usage, quota.Usage{
			Key:     quota.Key{Namespace: ref.Namespace, Blueprint: ref.Blueprint, Kind: u.Kind, Scope: u.Scope},
			Settled: u.Settled, Reserved: u.Reserved, Requests: u.Requests,
		})
	}

	return nil
}

// checkCombined checks the combined decision of a revision. The gates of the
// job come from it, and an effect that is not approve gives no gate. So a
// decision to deny, one with an unknown effect, an approve that names no requirement, and
// an allow that names one are refused.
func checkCombined(d *policy.Combined) error {
	if !d.Effect.Valid() {
		return fmt.Errorf("%w: the effect %q of the decision", selfservice.ErrInvalid, d.Effect)
	}

	// A denied submit is refused, so no revision has this decision.
	if d.Effect == policy.EffectDeny {
		return fmt.Errorf("%w: the policy denied the revision", selfservice.ErrInvalid)
	}

	if (d.Effect == policy.EffectApprove) != (len(d.Approvals) > 0) {
		return fmt.Errorf("%w: the decision %s has %d requirements", selfservice.ErrInvalid, d.Effect, len(d.Approvals))
	}

	for i := range d.Approvals {
		one := policy.Decision{
			Effect: policy.EffectApprove, Reasons: nil, Approvals: &d.Approvals[i], Engine: "", PolicyVersion: "",
		}
		if err := one.Validate(); err != nil {
			return fmt.Errorf("%w: requirement %d of the decision: %w", selfservice.ErrInvalid, i+1, err)
		}
	}

	return nil
}

// encodeJSON returns the JSON of v, without the HTML escapes that make a
// document longer than the one that the caller checked.
func encodeJSON(what string, v any, limit int) (string, error) {
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(v); err != nil {
		return "", fmt.Errorf("%w: encode the %s: %w", selfservice.ErrInvalid, what, err)
	}

	out := strings.TrimSuffix(buf.String(), "\n")
	if len(out) > limit {
		return "", fmt.Errorf("%w: the %s has %d bytes, the limit is %d", selfservice.ErrLimit, what, len(out), limit)
	}

	return out, nil
}

// decodeStrict decodes doc into v. It refuses a text above limit, a field that
// it does not know and text after the value.
func decodeStrict(doc string, limit int, v any) error {
	if len(doc) > limit {
		return fmt.Errorf("%w: %d bytes, the limit is %d", selfservice.ErrLimit, len(doc), limit)
	}

	dec := json.NewDecoder(strings.NewReader(doc))
	dec.DisallowUnknownFields()

	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %w", selfservice.ErrInvalid, err)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: text after the value", selfservice.ErrInvalid)
	}

	return nil
}
