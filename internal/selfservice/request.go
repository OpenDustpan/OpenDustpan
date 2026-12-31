package selfservice

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/policy"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Request is the record of a Self-service request. It is namespace data: the
// store checks the fence and appends the audit entries in the transaction
// of each write, and the backup of the namespace holds it.
type Request struct {
	CreatedAt time.Time
	UpdatedAt time.Time
	// Unit is the unit of the request, with its stable unit ID set, or the
	// zero value before the Self-service made it.
	Unit identity.Object
	ID   RequestID
	Ref  RequestRef
	Home Home
	// Ensure is what the last applied revision asked for, or empty when no
	// revision was applied.
	Ensure Ensure
	// UnitName is the tool's own name of the unit, as the blueprint
	// computed it at the first submit. It never changes.
	UnitName string
	// QuotaKeys are the keys of KindUnits that the unit of the request
	// counts in: the keys of the reservation of the create, with the scope
	// of the requester and of each group of the requester at the submit.
	// The reconcile schedule counts the settled units of each key from
	// these records, so a unit counts in the keys of its create, also after
	// its requester leaves a group.
	QuotaKeys []quota.Key
	// Last is the number of the newest revision, and Applied the number of
	// the last applied revision, or 0.
	Last    int
	Applied int
	// Version grows on each write. A write names the version that it read,
	// so a write on a stale read fails with ErrConflict.
	Version int64
}

// EngineDecision is the decision of one engine at one recheck point, as the
// revision records it. InputDigest is the SHA-256 of the input document, in
// hex.
type EngineDecision struct {
	Point       RecheckPoint
	Decision    policy.Decision
	InputDigest string
}

// Revision is one submit of a request document, or one change of the
// request file in git that the team's CI rendered.
type Revision struct {
	CreatedAt time.Time
	UpdatedAt time.Time
	// BreakGlass is set when the revision started its job through an active
	// freeze.
	BreakGlass *job.BreakGlass
	Request    RequestID
	Origin     Origin
	State      RevisionState
	Operation  Operation
	// Job is the job of the revision, or empty before its start and for a
	// revision from git.
	Job job.ID
	// JobVersion is the version of the job that gave State.
	JobVersion int64
	// Commit is the commit of a revision from git.
	Commit string
	// Reason is why the revision ended, for a terminal state other than
	// applied.
	Reason      string
	SubmittedBy string
	Agent       string
	// Reservation is the reservation of a create, or empty. A revision from
	// git that supersedes a create takes over its reservation.
	Reservation quota.ReservationID
	// KeyID is the random part of Key. The store makes it at the submit.
	KeyID string
	// Deadline is the time at which the expire schedule ends a revision with
	// no job or with a job that ended (ExpiryOf, RevisionDeadline). It moves
	// the deadline of a revision whose job has not ended from ExtendLead
	// before it. The reservation of a create ends at the same time.
	Deadline time.Time
	// Document is the document of the revision. For a request in git it is
	// a record of what the revision delivered, never a second home.
	Document Document
	// Decision is the combined policy decision at submit, which gives the
	// gates of the job.
	Decision  policy.Combined
	Decisions []EngineDecision
	// Applied is how the revision was applied. It is set exactly for
	// StateApplied.
	Applied *Applied
	// Failures are the failures of the recheck that rejected the revision.
	Failures []Failure
	// Usage is the quota usage that each recheck point saw.
	Usage            []quota.Usage
	Number           int
	BlueprintVersion int
}

// Key returns the start key of r: <request ID>/<number>/<key ID>. It is the
// start key of the operation of KindStart and the idempotency key of the job.
// A restore brings back an older request and keeps the durable operations, so
// the next revision can get a number that an earlier revision had. The key ID
// makes sure that no earlier operation has the key.
func (r *Revision) Key() string {
	return RevisionKey(r.Request, r.Number) + "/" + r.KeyID
}

// ReasonRestored is the reason of a revision that a restore ended.
const ReasonRestored = "restored"

// RestoredMessage is the message of the FailureRestored of a revision that a
// restore ended, and a part of its audit entry. The apply runs outside the
// server, so the restored data cannot say what it did.
const RestoredMessage = "The result is unknown. The apply may have changed the infrastructure after the backup. " +
	"A person must compare the infrastructure with the state before a new submit."

// Submission is the first write of a revision: the request, created or
// updated with the new Last, the revision in StateAccepted, and the audit
// entries of the submit. The store starts the durable operation of the
// start of the revision in the same transaction, for a revision of
// OriginAPI.
//
// Quota, Provision and Supersedes add writes to the same transaction, so
// that a failed submit keeps none of them.
type Submission struct {
	// Quota is the quota write of the submit, or nil when the blueprint
	// version has no rule that counts.
	Quota *QuotaWrite
	// Provision is set for a create from git: the store makes the empty
	// unit in the transaction of the submit and sets Request.Unit. A create
	// through the API makes its unit in the start operation instead.
	Provision *Provision
	Request   Request
	Revision  Revision
	Audit     []audit.Entry
	// Supersedes is the number of the revision in flight that a revision
	// from git replaces, or 0. The store moves that revision to
	// StateSuperseded with CheckSupersede. When both revisions are creates,
	// the new revision takes over the unit and the reservation of the old
	// one, and the store sets the end of the reservation to the new
	// deadline. The unit stays, and nothing is reserved twice.
	Supersedes int
}

// QuotaWrite is the quota write of a submit. The store writes it through
// the quota.Tx of its own transaction, after its other checks and in this
// order: Reserve of Reservation with the checks Units, then Record of the
// submit at Reservation.At, or at the time of the submit when Reservation
// is nil, with the checks Requests. A submit that a units limit refuses
// never counts in the window of a requests limit.
type QuotaWrite struct {
	// Reservation is the reservation of a create, with a random ID and EndsAt
	// equal to the deadline of the revision, or nil.
	Reservation *quota.Reservation
	Units       []quota.Check
	Requests    []quota.Check
}

// RevisionChange is one change of the state of a revision, made with the
// version of the request that the caller read.
type RevisionChange struct {
	Ref RequestRef
	// To is the new state. CheckTransition holds the rules.
	To RevisionState
	// Job is set when the change records the job of the revision.
	Job        job.ID
	JobVersion int64
	// Reason is why the revision ended. The store keeps ClipReason of it.
	Reason string
	// Failures are the failures of the revision. The store keeps
	// ClipFailures of them. So no text of a job or of an executor keeps a
	// revision in flight.
	Failures []Failure
	// Applied is how the revision was applied. A change to StateApplied needs
	// it, and each other change refuses it.
	Applied *Applied
	// Unit is set when the change records the unit that the Self-service made.
	// It must exist. A request keeps its unit while that unit exists,
	// and a revision whose unit someone deleted gets no other one.
	Unit identity.Object
	// Provision is set when the change makes the empty unit of a create. The
	// store makes it and records it on the request in one transaction, so a
	// crash never leaves a unit that no request owns. It is nil next to Unit.
	Provision *Provision
	Number    int
	Version   int64
}

// DeadlineChange moves the deadline of the revision Number of the request
// Ref, made with the version of the request that the caller read.
type DeadlineChange struct {
	Ref RequestRef
	// Deadline is the new deadline, after the old one: Expiry.Deadline.
	Deadline time.Time
	Number   int
	Version  int64
}

// The page sizes of ListRequests.
const (
	// DefaultListLimit is the page size of a filter with the limit 0.
	DefaultListLimit = 100
	// MaxListLimit is the largest page that a filter can ask for.
	MaxListLimit = 1000
	// maxFilterID is the length limit of an ID in a filter.
	maxFilterID = 128
)

// ListFilter selects requests for ListRequests. A zero field matches every request.
// Limit is 1 to MaxListLimit. Limit 0 takes DefaultListLimit.
type ListFilter struct {
	Namespace namespace.Name
	Blueprint string
	// UnitID selects the request of one unit.
	UnitID string
	States []RevisionState
	// After is the ID of the last request of the previous page.
	After RequestID
	Limit int
}

// Checked returns f with the page size that it takes. It returns ErrInvalid
// for a limit outside 0 to MaxListLimit, for an unknown state, and for a
// blueprint or an ID that no request can have. Each store
// adapter calls it, so each one has the same pages.
func (f ListFilter) Checked() (ListFilter, error) {
	if f.Limit < 0 || f.Limit > MaxListLimit {
		return f, fmt.Errorf("%w: limit %d, give 0 to %d", ErrInvalid, f.Limit, MaxListLimit)
	}

	if f.Limit == 0 {
		f.Limit = DefaultListLimit
	}

	for _, s := range f.States {
		if !s.Valid() {
			return f, fmt.Errorf("%w: revision state %q", ErrInvalid, s)
		}
	}

	if f.Blueprint != "" && !ValidName(f.Blueprint) {
		return f, fmt.Errorf("%w: blueprint name %q", ErrInvalid, f.Blueprint)
	}

	if !validFilterID(f.UnitID) || !validFilterID(string(f.After)) {
		return f, fmt.Errorf(
			"%w: an ID has at most %d lowercase letters, digits and hyphens", ErrInvalid, maxFilterID,
		)
	}

	return f, nil
}

// validFilterID reports whether s is empty or has the form of an ID of the
// server.
func validFilterID(s string) bool {
	for i := range len(s) {
		if c := s[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}

	return len(s) <= maxFilterID
}

// KindStart is the durable operation that makes the unit of a revision and
// starts its job, with the start key of Revision.Key. A restore ends the
// revision and keeps this operation, so the operation does nothing for a
// revision that is terminal.
const KindStart durable.Kind = "self-service.start"

// KindQuota is the durable operation that settles or releases the
// reservation of a revision, and deletes the empty unit of a create that
// did not apply, with the start key of QuotaKey. It starts only when the
// revision is terminal, and a revision with a job is terminal only after
// its job (ExpiryOf), so it never runs under a job that has not ended. A create that a create
// from git superseded starts none: its unit and its reservation belong to
// the new revision. A create that another revision from git superseded starts
// one. The Self-service cancels the job of a superseded revision after the
// store write, so the operation waits until that job ended. A create that a
// restore ended starts one with the key of RestoredQuotaKey, and its job can
// be one that has not ended. A create whose unit has state settles its
// reservation in each case, so that the unit counts.
const KindQuota durable.Kind = "self-service.quota"

// KindExpire is the schedule that applies ExpiryOf to each revision in
// flight at or after ExtendLead before its deadline. It runs at least once
// each hour. It ends a revision only when the revision has
// no job or its job ended, with Store.Change, which starts the operation of
// KindQuota of a create. For a job that has not ended, it cancels the job
// when the job model allows it, moves the deadline and the end time of the
// reservation by quota.ReservationGrace with Store.Extend, and checks the
// revision again on the next run. So it never releases a reservation or
// removes a unit under a job that has not ended.
const KindExpire durable.Kind = "self-service.expire"

// QuotaKey returns the start key of the operation of KindQuota of the
// start key revision of a revision: <Revision.Key>/quota.
func QuotaKey(revision string) string {
	return revision + "/quota"
}

// RestoredQuotaKey returns the start key of the operation of KindQuota of a
// revision that a restore ends: <QuotaKey>/<id>. The operation with the key of
// QuotaKey can exist and be ended, because the revision ended after the backup.
// The caller gives a new random id to each end.
func RestoredQuotaKey(revision, id string) string {
	return QuotaKey(revision) + "/" + id
}

// StartRequestFor returns the job start of revision rev of request req,
// from blueprint version v. The idempotency key is the revision key, so a
// retry of the start gives one job. A request in git gives a write-back job
// that edits the request file, and a request in OpenDustpan gives a runner
// job on the pool of the blueprint. The code location of a runner job is
// the rendered snapshot of the revision, which the Self-service renders once at
// the start and the job spec names by its SHA-256, so each phase runs the
// same bytes. It returns ErrInvalid for an operation with no job.
func StartRequestFor(req *Request, rev *Revision, v *Version, reason string) (job.StartRequest, error) {
	out := job.StartRequest{
		Unit:           req.Unit,
		Operation:      job.OperationApply,
		Purpose:        "",
		Executor:       job.ExecutorRunner,
		Location:       job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""},
		Pool:           v.Blueprint.Platform.Pool,
		RequiredLabels: nil,
		Edits:          nil,
		Delivery:       "",
		Source:         job.SourceSelfService,
		IdempotencyKey: rev.Key(),
		Reason:         reason,
		BreakGlass:     rev.BreakGlass,
		Trigger:        nil,
		Channel:        audit.ChannelAPI,
		SourceIP:       "",
		UserAgent:      "",
		RequestID:      "",
	}

	switch rev.Operation {
	case OperationCreate, OperationUpdate:
	case OperationDestroy:
		out.Operation = job.OperationDestroy
	case OperationNone:
		return job.StartRequest{}, fmt.Errorf("%w: a revision with no change starts no job", ErrInvalid)
	default:
		return job.StartRequest{}, fmt.Errorf("%w: the operation %q starts no job", ErrInvalid, rev.Operation)
	}

	if req.Home.Kind != HomeGit {
		return out, nil
	}

	edit, err := requestFileEdit(&rev.Document)
	if err != nil {
		return job.StartRequest{}, err
	}

	ref := rev.Document.Ref()
	out.Operation = job.OperationApply
	out.Executor = job.ExecutorWriteBack
	out.Pool = ""
	out.Location = job.Location{
		Connection: req.Home.Connection, Repository: req.Home.Repository, Ref: req.Home.Ref,
		Directory: GitDir(ref), Revision: "",
	}
	out.Edits = []job.FileEdit{edit}
	out.Delivery = req.Home.Delivery

	if out.Delivery == "" {
		out.Delivery = job.DeliveryReviewRequest
	}

	return out, nil
}

// GateFor returns the approval gates that the combined Self-service decision d
// gives to the first phase that changes: one gate for each requirement of
// d, and none for a decision that is not approve. The job model needs each
// gate of a phase, so a change needs each requirement. Each gate needs the
// approvals of its requirement by members of its groups, and never counts
// the requester: AllowSelf is false, so a requester cannot approve its own
// request, also when it is in a group of the gate. bindPlan binds the
// approvals to the plan of the phase before, when there is one.
//
// The policy names its groups. GateFor resolves each name to the ID of the
// group that has the name now, and the gate keeps the IDs, so a group that
// someone made again with the same name later does not count. It returns an
// error that wraps gate.ErrApprovers for a group that does not exist or whose
// name is not valid.
func GateFor(ctx context.Context, d *policy.Combined, bindPlan bool, groups gate.GroupResolver) ([]job.Gate, error) {
	if d.Effect != policy.EffectApprove {
		return nil, nil
	}

	out := make([]job.Gate, 0, len(d.Approvals))

	for i, a := range d.Approvals {
		refs, err := gate.ResolveGroups(ctx, groups, a.Groups)
		if err != nil {
			return nil, fmt.Errorf("resolve the approver groups of the policy: %w", err)
		}

		names, ids := make([]string, len(refs)), make([]string, len(refs))
		for i, ref := range refs {
			names[i], ids[i] = ref.Name, ref.ID
		}

		out = append(out, job.Gate{
			Type: job.GateApproval, Name: fmt.Sprintf("requirement-%d", i+1), Approvals: a.Count, Groups: names,
			GroupIDs:  ids,
			AllowSelf: false, Timeout: 0, BindPlan: bindPlan,
			Users:   nil,
			UserIDs: nil, MachineIDs: nil, HumansOnly: false,
			UnitOwners: false,
			Scope:      gate.Scope{},
			FreshAuth:  gate.NoFreshAuth(),
		})
	}

	return out, nil
}

// EditableRequestFile returns the predicate that the Self-service gives to
// job.ValidateEdits for the write-back job of ref, whose code location has
// the directory dir: it allows exactly the request file of ref, at
// GitPath(ref), and no other file. The path must be RequestFile as it is,
// and dir must be GitDir(ref), so no other spelling of the path passes.
func EditableRequestFile(ref RequestRef, dir string) func(p string) bool {
	return func(p string) bool {
		return dir == GitDir(ref) && p == RequestFile
	}
}

// requestFileEdit returns the edit of the request file that writes d: one
// key for each top-level field of the file. The write-back executor changes
// only these keys, and refuses the edit when a key changed after the base.
func requestFileEdit(d *Document) (job.FileEdit, error) {
	data, err := d.Encode()
	if err != nil {
		return job.FileEdit{}, err
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return job.FileEdit{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	keys := make(map[string][]byte, len(fields))
	for k, v := range fields {
		keys[k] = v
	}

	return job.FileEdit{Path: RequestFile, Keys: keys}, nil
}

// ActionStateApply is the action of the audit entry of a revision that the
// state write of its job applied.
const ActionStateApply = "self-service:apply-revision"

// StateWrite is one final state write of a unit, as the store of the tool knows
// it.
type StateWrite struct {
	Unit identity.Object
	// Version is the ID of the state version.
	Version string
	// Job is the job claim of the job token of the write. It counts only with the
	// credential identity.CredentialJobToken. It is empty for each other
	// credential, for example the one of a person. The commit that a tool
	// reports is no claim, so it is not here.
	Job job.ID
	// Subject, PrincipalKind and TokenID name the principal of the write, and
	// Credential is the kind of the credential that the server checked.
	Subject       string
	PrincipalKind string
	Credential    identity.Credential
	TokenID       string
	// Bootstrap is the answer of principal.IsBootstrapIdentity for the
	// principal of the write.
	Bootstrap bool
	// Succeeded is true only when the tool reported that its apply or its
	// destroy ended with success. A failed apply writes a final state too. With
	// false, the end of the job decides the state of the revision.
	Succeeded bool
	// Owned is true when a request owns the unit. The statement that writes the
	// state returns it, so a unit with no request costs no round trip.
	Owned bool
}
