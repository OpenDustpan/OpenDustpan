package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/serviceclass/serviceclasstest"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres"
	storefixture "opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// jobDomain makes the rows that the job stores need, on the real
// namespaces, workspaces, manual locks and audit chain of one PostgreSQL store.
type jobDomain struct {
	s *postgres.Store
}

var _ jobtest.Domain = (*jobDomain)(nil)

func (d *jobDomain) CreateNamespace(ctx context.Context, name namespace.Name) (namespace.Fence, error) {
	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.UnixMilli(1_700_000_000_000).UTC(),
		Name:                name,
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := d.s.CreateNamespace(ctx, ns); err != nil {
		return namespace.Fence{}, fmt.Errorf("create namespace: %w", err)
	}

	return ns.Fence(), nil
}

// IDOf returns the ID of a principal that the fixture created.
func (d *jobDomain) IDOf(ctx context.Context, subject string) (string, error) {
	p, err := d.s.GetPrincipalBySubject(ctx, subject)
	if err != nil {
		return "", fmt.Errorf("read fixture principal: %w", err)
	}

	return p.ID, nil
}

// DisablePrincipal disables a principal that the fixture created.
func (d *jobDomain) DisablePrincipal(ctx context.Context, subject string) error {
	p, err := d.s.GetPrincipalBySubject(ctx, subject)
	if err != nil {
		return fmt.Errorf("read fixture principal: %w", err)
	}

	at := time.UnixMilli(1_700_000_000_000).UTC()
	if err := d.s.DisablePrincipal(ctx, p.ID, storetest.ServerChange(at, principal.Ref(p.ID))); err != nil {
		return fmt.Errorf("disable principal: %w", err)
	}

	return nil
}

func (d *jobDomain) CreatePrincipal(ctx context.Context, subject string, kind identity.Kind) error {
	at := time.UnixMilli(1_700_000_000_000).UTC()
	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: ident.NewID(principal.IDPrefix),
		Subject: subject, DisplayName: subject, Kind: principal.Kind(kind), Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	if err := d.s.CreatePrincipal(ctx, p, jobDomainPrincipalEntry(p.ID, at)); err != nil {
		return fmt.Errorf("create principal: %w", err)
	}

	return nil
}

func (d *jobDomain) CreateGroupWithMember(ctx context.Context, name, subject string) (string, error) {
	return storefixture.CreateGroupWithMember(ctx, d.s, name, subject)
}

func (d *jobDomain) RemoveGroupMember(ctx context.Context, groupID, subject string) error {
	return storefixture.RemoveGroupMember(ctx, d.s, groupID, subject)
}

// jobDomainPrincipalEntry returns a valid audit entry of a principal create.
func jobDomainPrincipalEntry(id string, at time.Time) audit.Entry {
	return audit.Entry{
		At: at, Namespace: audit.ServerScope, Subject: "tester", IDPSubject: "", TokenID: "",
		Action: "server:manage-principals", Object: principal.Ref(id), Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "",
		Origin: nil,
	}
}

func (d *jobDomain) CreateUnit(
	ctx context.Context, fence namespace.Fence, tool, name string,
) (identity.Object, error) {
	now := time.UnixMilli(1_700_000_000_000).UTC()

	switch tool {
	case "opentofu":
		ref, err := workspace.ParseName(name)
		if err != nil {
			return identity.Object{}, fmt.Errorf("workspace name: %w", err)
		}

		w := workspace.Workspace{
			NamespaceID:  "",
			CreatedAt:    now,
			UpdatedAt:    now,
			Lock:         workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""},
			LastRelease:  workspace.NoRelease(),
			ID:           workspace.ID(ident.NewID("ws-")),
			Ref:          workspace.Ref{Namespace: fence.Namespace, Name: ref},
			Revision:     1,
			Overrides:    namespace.Overrides{Forced: false, Unlocked: false},
			Origin:       identity.StateOrigin{Job: "", Commit: ""},
			InCollection: false,
		}

		if err := d.s.CreateWorkspace(ctx, w, fence); err != nil {
			return identity.Object{}, fmt.Errorf("create workspace: %w", err)
		}
	case "pulumi":
		project, stackName, _ := strings.Cut(name, "/")
		st := stack.Stack{
			NamespaceID: "",
			CreatedAt:   now, UpdatedAt: now, Tags: map[string]string{},
			Ref: stack.Ref{
				Namespace: fence.Namespace, Project: stack.ProjectName(project), Stack: stack.Name(stackName),
			},
			ID: stack.ID(ident.NewID("stk-")), Version: 0,
		}

		if err := d.createPlacedStack(ctx, st, fence); err != nil {
			return identity.Object{}, err
		}
	default:
		return identity.Object{}, fmt.Errorf("%w: tool %q", identity.ErrInvalidObject, tool)
	}

	entries, err := d.s.ListUnits(ctx, fence.Namespace)
	if err != nil {
		return identity.Object{}, fmt.Errorf("list units: %w", err)
	}

	for i := range entries {
		e := &entries[i]

		if e.Tool == tool && e.Name == name {
			o, err := identity.UnitObject(tool, fence.Namespace, name)
			if err != nil {
				return identity.Object{}, fmt.Errorf("unit object: %w", err)
			}

			return o.WithUnitID(e.UnitID), nil
		}
	}

	return identity.Object{}, fmt.Errorf("%w: unit %s not in the inventory", identity.ErrInvalidObject, name)
}

func (d *jobDomain) RenameUnit(
	ctx context.Context, fence namespace.Fence, unit identity.Object, newName string,
) (identity.Object, error) {
	ref, err := pulumiRef(fence.Namespace, unit)
	if err != nil {
		return identity.Object{}, err
	}

	_, stackName, _ := strings.Cut(newName, "/")

	entry := renameTestEntry(fence.Namespace, ref)
	if err = d.s.RenameStack(ctx, ref, stack.Name(stackName), fence, entry); err != nil {
		return identity.Object{}, fmt.Errorf("rename stack: %w", err)
	}

	o, err := identity.UnitObject("pulumi", fence.Namespace, newName)
	if err != nil {
		return identity.Object{}, fmt.Errorf("unit object: %w", err)
	}

	return o.WithUnitID(unit.UnitID()), nil
}

func (d *jobDomain) RemoveUnit(ctx context.Context, fence namespace.Fence, unit identity.Object) error {
	entry := lockEntry(fence.Namespace, manuallock.UnitTarget(collection.UnitRef{
		Namespace: fence.Namespace, Tool: unit.Tool(), Name: unit.UnitName(),
	}))
	entry.Action = "unit:delete"
	entry.At = time.UnixMilli(1_700_000_300_000).UTC()

	deletion := inventory.Deletion{Entry: entry, PurgeAfter: entry.At.Add(inventory.DeletedRetention)}
	if unit.Tool() == workspace.InventoryTool {
		name, err := workspace.ParseName(unit.UnitName())
		if err != nil {
			return fmt.Errorf("workspace name: %w", err)
		}
		ref := workspace.Ref{Namespace: unit.Namespace(), Name: name}
		if err = workspacetest.ForceDelete(ctx, d.s, ref, fence, deletion); err != nil {
			return fmt.Errorf("delete workspace: %w", err)
		}

		return nil
	}

	ref, err := pulumiRef(fence.Namespace, unit)
	if err != nil {
		return err
	}

	if err := d.s.DeleteStack(ctx, ref, fence, stack.EmptyGuard(), deletion); err != nil {
		return fmt.Errorf("delete stack: %w", err)
	}

	return nil
}

// pulumiRef returns the stack reference of a Pulumi unit.
func pulumiRef(ns namespace.Name, unit identity.Object) (stack.Ref, error) {
	if unit.Tool() != "pulumi" {
		return stack.Ref{}, fmt.Errorf("%w: tool %q", identity.ErrInvalidObject, unit.Tool())
	}

	project, stackName, _ := strings.Cut(unit.UnitName(), "/")

	return stack.Ref{Namespace: ns, Project: stack.ProjectName(project), Stack: stack.Name(stackName)}, nil
}

func (d *jobDomain) BumpFence(ctx context.Context, fence namespace.Fence) (namespace.Fence, error) {
	if _, err := d.s.BumpFailoverVersions(ctx); err != nil {
		return namespace.Fence{}, fmt.Errorf("bump failover versions: %w", err)
	}

	ns, err := d.s.GetNamespace(ctx, fence.Namespace)
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("get namespace: %w", err)
	}

	return ns.Fence(), nil
}

// writeStateHolder is the holder of the lock that WriteState takes.
const writeStateHolder = "state-writer"

// writeStatePendingCap bounds the pending state versions of WriteState.
const writeStatePendingCap = 10

// WriteState returns the jobtest.StateWriter of the store: it writes the
// state of unit through the workspace store, as an OpenTofu state write does,
// and returns the state version that the write made current. A final write
// releases the lock, as the end of an apply does.
func (d *jobDomain) WriteState() jobtest.StateWriter {
	return func(
		ctx context.Context, fence namespace.Fence, unit identity.Object, final bool,
	) (string, error) {
		if unit.Tool() != "opentofu" {
			return "", fmt.Errorf("%w: tool %q", identity.ErrInvalidObject, unit.Tool())
		}

		w, err := d.lockForStateWrite(ctx, fence, unit)
		if err != nil {
			return "", err
		}

		sv, err := d.declareStateWrite(ctx, fence, w)
		if err != nil {
			return "", err
		}

		if final {
			if releaseErr := d.releaseStateWrite(ctx, fence, w.ID); releaseErr != nil {
				return "", releaseErr
			}
		}

		return sv.ID.String(), nil
	}
}

func (d *jobDomain) PutManualLock(
	ctx context.Context, fence namespace.Fence, target manuallock.Target, holder, reason string,
) error {
	l := manuallock.Lock{Since: time.Now().UTC(), Target: target, Holder: holder, Reason: reason}

	return d.s.PutLock(ctx, l, fence, lockEntry(fence.Namespace, target))
}

func (d *jobDomain) RemoveManualLock(ctx context.Context, fence namespace.Fence, target manuallock.Target) error {
	_, err := d.s.ForceRemoveLock(ctx, target, fence, lockEntry(fence.Namespace, target))

	return err
}

func lockEntry(ns namespace.Name, target manuallock.Target) audit.Entry {
	return audit.Entry{
		At: time.Now().UTC(), Namespace: ns, Subject: "tester", IDPSubject: "", TokenID: "",
		Action: "unit:lock", Object: target.String(), Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "",
		PrincipalKind: "", JobID: "",
		Origin: nil,
	}
}

// renameTestEntry returns a valid audit entry for a rename of ref in ns.
func renameTestEntry(ns namespace.Name, ref stack.Ref) audit.Entry {
	return audit.Entry{
		At: time.UnixMilli(1_700_000_300_000).UTC(), Namespace: ns, Subject: "tester", IDPSubject: "", TokenID: "",
		Action: "unit:manage", Object: "pulumi:" + ns.String() + "/" + ref.Project.String() + "/" + ref.Stack.String(),
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "",
		PrincipalKind: "", JobID: "",
		Origin: nil,
	}
}

// stepAppender is what the job store of both adapters adds to job.Store: the
// write of a step record, which checks the claim and which the recorder of a
// running phase uses.
type stepAppender interface {
	AppendStepRecord(ctx context.Context, pc job.PhaseClaim, r job.StepRecord) error
}

func (d *jobDomain) RecordStepBegin(ctx context.Context, pc job.PhaseClaim, r job.StepRecord) error {
	a, ok := d.s.Jobs().(stepAppender)
	if !ok {
		return fmt.Errorf("the job store has no step record write: %w", job.ErrUnsupported)
	}

	return a.AppendStepRecord(ctx, pc, r)
}

func (d *jobDomain) AuditEntries(ctx context.Context, ns namespace.Name) ([]audit.Entry, error) {
	var out []audit.Entry

	for before := int64(0); ; {
		listing, err := d.s.List(ctx, ns, audit.Page{Size: audit.MaxPageSize, Before: before})
		if err != nil {
			return nil, fmt.Errorf("list audit: %w", err)
		}

		out = append(out, listing.Entries...)

		if n := len(listing.Entries); n > 0 {
			before = listing.Entries[n-1].Sequence
		}

		if !listing.More {
			break
		}
	}

	slices.SortFunc(out, func(a, b audit.Entry) int { return int(a.Sequence - b.Sequence) })

	return out, nil
}

// CreateProfile implements jobtest.Domain. It writes the row only, so that the
// audit log of the case holds the entries of the jobs alone.
func (d *jobDomain) CreateProfile(ctx context.Context, ns namespace.Name, id string) error {
	return d.s.ExecForTest(ctx, `INSERT INTO profiles (namespace_id, id, name, latest, created_by, created_at_ms,
		updated_at_ms, deleted_at_ms, purge_after_ms, deletion_protection)
		SELECT id, $1, $2, 1, 'al', 1, 1, 0, 0, false FROM namespaces WHERE name = $3`, id, id, ns.String())
}

// DeleteProfile implements jobtest.Domain.
func (d *jobDomain) DeleteProfile(ctx context.Context, fence namespace.Fence, id string, e audit.Entry) error {
	return d.s.Profiles().Delete(ctx, profile.Deletion{
		Namespace: fence.Namespace, ID: profile.ID(id), Latest: 0, PurgeAfter: e.At.Add(profile.DeletedRetention),
	}, fence, []audit.Entry{e})
}

// DamageJobBody implements jobtest.Domain. It writes a body that no decoder
// reads, as a restore or another version of the server leaves one.
func (d *jobDomain) DamageJobBody(ctx context.Context, id job.ID) error {
	return d.s.ExecForTest(ctx, `UPDATE jobs SET body = '{' WHERE id = $1`, string(id))
}

// CutJobBody implements jobtest.Domain.
func (d *jobDomain) CutJobBody(ctx context.Context, id job.ID) error {
	return d.s.ExecForTest(ctx, `UPDATE jobs SET body = left(body, -1) WHERE id = $1`, string(id))
}

// ReplaceInJobBody implements jobtest.Domain.
func (d *jobDomain) ReplaceInJobBody(ctx context.Context, id job.ID, old, text string) error {
	return d.s.ExecForTest(ctx, `UPDATE jobs SET body = replace(body, $1, $2) WHERE id = $3`,
		old, text, string(id))
}

// SetJobUnitID implements jobtest.Domain. It writes the unit ID with no
// check, as a restore or another version of the server leaves a row.
func (d *jobDomain) SetJobUnitID(ctx context.Context, id job.ID, unitID string) error {
	return d.s.ExecForTest(ctx, `UPDATE jobs SET unit_id = $1 WHERE id = $2`, unitID, string(id))
}

// SetJobStates implements jobtest.Domain. It writes the state with no check.
func (d *jobDomain) SetJobStates(ctx context.Context, ns namespace.Name, state job.State) error {
	return d.s.ExecForTest(ctx,
		`UPDATE jobs SET state = $1 WHERE namespace_id = (SELECT id FROM namespaces WHERE name = $2)`,
		string(state), ns.String())
}

// SetJobOperation implements jobtest.Domain. It writes the operation with no
// check, as a restore or another version of the server leaves a row.
func (d *jobDomain) SetJobOperation(ctx context.Context, id job.ID, op durable.ID) error {
	return d.s.ExecForTest(ctx, `UPDATE jobs SET current_operation = $1 WHERE id = $2`, string(op), string(id))
}

// SetOperationClaim implements jobtest.Domain. It writes the claim with no
// check, as a restore or another version of the server leaves a row.
func (d *jobDomain) SetOperationClaim(
	ctx context.Context, op durable.ID, state, owner string, expires time.Time,
) error {
	return d.s.ExecForTest(ctx,
		`UPDATE durable_operations SET state = $1, claim_owner = $2, claim_expires_at_ms = $3 WHERE id = $4`,
		state, owner, expires.UnixMilli(), string(op))
}

// createPlacedStack makes st and puts it in a collection: the stores refuse
// the state writes of a stack in no collection.
func (d *jobDomain) createPlacedStack(ctx context.Context, st stack.Stack, fence namespace.Fence) error {
	if err := d.s.CreateStack(ctx, st, fence); err != nil {
		return fmt.Errorf("create stack: %w", err)
	}

	if err := storetest.PlaceStackCtx(ctx, d.s, st.Ref); err != nil {
		return fmt.Errorf("place stack: %w", err)
	}

	return nil
}

// lockForStateWrite returns the workspace of unit, locked for a state write. A
// workspace that is not locked takes the lock in the same write.
func (d *jobDomain) lockForStateWrite(
	ctx context.Context, fence namespace.Fence, unit identity.Object,
) (workspace.Workspace, error) {
	w, err := d.s.GetWorkspaceByID(ctx, workspace.ID(unit.UnitID()))
	if err != nil {
		return workspace.Workspace{}, fmt.Errorf("get workspace: %w", err)
	}

	if w.Lock.Locked() {
		return w, nil
	}

	now := time.Now().UTC()

	w.Lock = workspace.Lock{
		LockedAt: now,
		ID:       ident.NewID("lock-"),
		Holder:   writeStateHolder,
		Reason:   "state write",
		TokenID:  "",
		JobID:    "",
	}
	w.Revision++
	w.UpdatedAt = now

	if saveErr := d.s.SaveWorkspace(ctx, w, fence); saveErr != nil {
		return workspace.Workspace{}, fmt.Errorf("lock workspace: %w", saveErr)
	}

	return w, nil
}

// declareStateWrite declares and finalizes a state version of the locked
// workspace w, under its lock.
func (d *jobDomain) declareStateWrite(
	ctx context.Context, fence namespace.Fence, w workspace.Workspace,
) (workspace.StateVersion, error) {
	lineage, serial := "lineage-1", int64(1)

	current, err := d.s.CurrentStateVersion(ctx, w.ID)
	switch {
	case err == nil:
		lineage, serial = current.Lineage, current.Serial+1
	case errors.Is(err, workspace.ErrNoState):
		// The unit has no state: the first write sets its own lineage and serial.
	default:
		return workspace.StateVersion{}, fmt.Errorf("read current state: %w", err)
	}

	tok, err := token.New()
	if err != nil {
		return workspace.StateVersion{}, fmt.Errorf("new upload capability: %w", err)
	}

	now := time.Now().UTC()

	sv := workspace.StateVersion{
		CreatedAt: now, FinalizedAt: time.Time{}, UploadExpiresAt: now.Add(workspace.UploadWindow),
		Upload: tok.Digest(), ID: workspace.StateVersionID(ident.NewID("sv-")), Workspace: w.ID,
		Holder: w.Lock.Holder, LockID: w.Lock.ID, Lineage: lineage, Status: workspace.StatusPending,
		Content: "", Outputs: nil, MD5: [16]byte{1, 2, 3}, Serial: serial, Size: 0, Force: false,
		UnlockedWrite: false, Sealed: true, SensitiveMarks: nil, RestoredFrom: "", FenceBy: "",
		ClientEncrypted: workspace.ClientEncryptedNo,
		Origin:          identity.StateOrigin{Job: "", Commit: ""},
		Received:        workspace.UploadReceipt{MD5: [16]byte{}, Size: 0},
	}

	key := blob.Key("state-write/" + sv.ID.String())

	if err = d.s.CreateStateVersion(ctx, sv, fence, writeStatePendingCap); err != nil {
		return workspace.StateVersion{}, fmt.Errorf("declare state version: %w", err)
	}

	if _, err = d.s.RecordUploadAttempt(ctx, sv.ID, key, fence); err != nil {
		return workspace.StateVersion{}, fmt.Errorf("record upload attempt: %w", err)
	}

	sv.Content = key
	sv.FinalizedAt = now

	if err = d.s.FinalizeStateVersion(ctx, sv, fence); err != nil {
		return workspace.StateVersion{}, fmt.Errorf("finalize state version: %w", err)
	}

	return sv, nil
}

// releaseStateWrite releases the lock of the workspace id and records the
// release, which makes the current state version final.
func (d *jobDomain) releaseStateWrite(ctx context.Context, fence namespace.Fence, id workspace.ID) error {
	w, err := d.s.GetWorkspaceByID(ctx, id)
	if err != nil {
		return fmt.Errorf("get workspace to release: %w", err)
	}

	now := time.Now().UTC()
	lock := w.Lock

	w.Lock = workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""}
	w.LastRelease = workspace.Release{
		At: now, LockID: lock.ID, Holder: lock.Holder, By: writeStateHolder, Kind: workspace.ReleaseNormal,
	}
	w.Revision++
	w.UpdatedAt = now

	if saveErr := d.s.SaveWorkspace(ctx, w, fence); saveErr != nil {
		return fmt.Errorf("release workspace: %w", saveErr)
	}

	return nil
}

// allowApplyGate accepts every apply phase: the cases of the suite do not
// check the claim gate.
type allowApplyGate struct{}

func (allowApplyGate) ApplyClaimHeld(context.Context, job.PhaseClaim) error { return nil }

// dropDenials keeps no entry: allowApplyGate denies nothing.
type dropDenials struct{}

func (dropDenials) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	return e, nil
}

// allowApplyClaimer returns a claimer over the stores with allowApplyGate.
func allowApplyClaimer(
	t *testing.T, jobs job.Store, operations durable.Store, namespaces job.NamespaceReader,
) *job.DurableClaimer {
	t.Helper()

	c, err := job.NewApplyClaimer(job.ApplyClaimerConfig{
		Jobs: jobs, Operations: operations, Namespaces: namespaces, Gates: jobtest.NoGates{},
		Gate: allowApplyGate{}, Denials: dropDenials{},
	})
	if err != nil {
		t.Fatalf("claimer with the apply gate: %v", err)
	}

	return c
}

// classifyStarter returns the function that gives a stored person of s a
// classification.
func classifyStarter(s *postgres.Store) func(t *testing.T, principalID string) {
	return func(t *testing.T, principalID string) {
		t.Helper()

		for _, statement := range serviceclasstest.ClassifySQL(principalID) {
			if err := s.ExecForTest(t.Context(), statement); err != nil {
				t.Fatalf("classify %s: %v", principalID, err)
			}
		}
	}
}

// jobHarness returns the harness of the suite of job.Store over s.
func jobHarness(t *testing.T, s *postgres.Store) jobtest.Harness {
	t.Helper()

	j := s.Jobs()
	setFreshSettingOff(t, j)

	ops := s.DurableOperationsPort()
	d := &jobDomain{s: s}

	return jobtest.Harness{
		Classes: s, Classify: classifyStarter(s), Tokens: s.JobTokens(),
		Jobs: j, Durable: ops, Freezes: j, Namespaces: s,
		Claimer: allowApplyClaimer(t, j, ops, s),
		Domain:  d, WriteState: d.WriteState(), Claims: s, Outbox: s.Notifications(),
		KeyRecords: s.Idempotency(idempotencytest.TestWrapper(t, 1)),
		FailAudit: func(t *testing.T) {
			t.Helper()

			// The trigger fails each insert into the audit log, so the append
			// of a create fails after the insert of the job.
			for _, q := range []string{
				`CREATE FUNCTION fail_audit() RETURNS trigger LANGUAGE plpgsql AS
$$ BEGIN RAISE EXCEPTION 'forced audit failure'; END $$`,
				`CREATE TRIGGER fail_audit BEFORE INSERT ON audit_entries
FOR EACH ROW EXECUTE FUNCTION fail_audit()`,
			} {
				if _, err := postgres.Pool(s).Exec(t.Context(), q); err != nil {
					t.Fatalf("create the audit fault: %v", err)
				}
			}
		},
		AgeJob: func(t *testing.T, id job.ID, by time.Duration) {
			t.Helper()

			_, err := postgres.Pool(s).Exec(t.Context(),
				`UPDATE jobs SET created_at_ms = created_at_ms - $1 WHERE id = $2`, by.Milliseconds(), string(id))
			if err != nil {
				t.Fatalf("age job %s: %v", id, err)
			}
		},
	}
}

func TestJobConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	jobtest.Run(t, func(t *testing.T) jobtest.Harness {
		t.Helper()

		s := open(t, base)
		return jobHarness(t, s)
	})
}

// TestJobMaintenanceRace runs the race of a claim and the start of maintenance
// mode with two instances on one PostgreSQL database.
func TestJobMaintenanceRace(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL maintenance race", envURL)
	}

	jobtest.RunMaintenanceRace(t, func(t *testing.T) (jobtest.Harness, job.Store, maintenance.Store) {
		t.Helper()

		schemaURL := isolatedURL(t, base)
		s, other := openURL(t, schemaURL), openURL(t, schemaURL)

		j := s.Jobs()
		setFreshSettingOff(t, j)

		ops := s.DurableOperationsPort()
		d := &jobDomain{s: s}

		h := jobtest.Harness{
			Jobs: j, Durable: ops, Freezes: j, Namespaces: s,
			Claimer: allowApplyClaimer(t, j, ops, s),
			Domain:  d, WriteState: d.WriteState(), Claims: s, Outbox: s.Notifications(),
			FailAudit: nil, AgeJob: nil, KeyRecords: nil, Classes: nil, Classify: nil, Tokens: nil,
		}

		entering := other.Jobs()

		return h, entering, other
	})
}

// TestJobStartFailsClosedOnUnitReadFailure proves that a start fails closed when
// the read of the namespace of the unit fails in the PostgreSQL store.
func TestJobStartFailsClosedOnUnitReadFailure(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL job tests", envURL)
	}

	var logs bytes.Buffer

	jobtest.RunUnitReadFailure(t, func(t *testing.T) jobtest.UnitReadFailure {
		t.Helper()

		s, _ := openUnitStateStoreWithLogger(t, slog.New(slog.NewTextHandler(&logs, nil)))
		j := s.Jobs()
		setFreshSettingOff(t, j)

		ops := s.DurableOperationsPort()
		d := &jobDomain{s: s}

		return jobtest.UnitReadFailure{
			Harness: jobtest.Harness{
				Jobs:       j,
				Durable:    ops,
				Freezes:    j,
				Namespaces: s,
				Claimer:    allowApplyClaimer(t, j, ops, s),
				Domain:     d,
				WriteState: d.WriteState(),
				FailAudit:  nil,
				Claims:     nil,
				AgeJob:     nil,
				Outbox:     nil,
				KeyRecords: nil,
				Classes:    nil,
				Classify:   nil,
				Tokens:     nil,
			},
			Denials: s,
			FailUnitRead: func(t *testing.T) string {
				t.Helper()

				// The query of the unit reads the column namespace of the inventory.
				const q = `ALTER TABLE inventory RENAME COLUMN namespace TO namespace_gone`
				if _, err := postgres.Pool(s).Exec(t.Context(), q); err != nil {
					t.Fatalf("make the unit read fail: %v", err)
				}

				return "select namespace of unit"
			},
			IsDriverError: func(err error) bool {
				_, ok := errors.AsType[*pgconn.PgError](err)

				return ok
			},
		}
	})

	checkUnitReadLog(t, logs.String())
}

// checkUnitReadLog fails t unless logs holds the cause of the failed read of
// the unit one time, at error level, with the text of the driver.
func checkUnitReadLog(t *testing.T, logs string) {
	t.Helper()

	const line = `level=ERROR msg="read the namespace of the unit of a job"`
	if n := strings.Count(logs, line); n != 1 {
		t.Fatalf("log lines of the failed read = %d, want 1: %s", n, logs)
	}

	if !strings.Contains(logs, "SQLSTATE 42703") {
		t.Fatalf("log = %s, want the text of the driver", logs)
	}
}

// TestUnitNamespaceReturnsTheReadError proves that UnitNamespace returns an
// error and no found unit when the read of the unit fails, and that the error
// is job.ErrInvalid and job.ErrUnitOutsideFence with no driver error in its
// chain.
func TestUnitNamespaceReturnsTheReadError(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL job tests", envURL)
	}

	s := open(t, base)

	// The query of the unit reads the column namespace of the inventory.
	const q = `ALTER TABLE inventory RENAME COLUMN namespace TO namespace_gone`
	if _, err := postgres.Pool(s).Exec(t.Context(), q); err != nil {
		t.Fatalf("make the unit read fail: %v", err)
	}

	var (
		ns      namespace.Name
		found   bool
		readErr error
	)

	// The failed statement aborts the transaction, so the commit of the read
	// can fail too. The case checks the answer of UnitNamespace only.
	err := postgres.JobRead(t.Context(), s, func(tx jobstore.Tx) error {
		ns, found, readErr = tx.UnitNamespace(t.Context(), "unit-1")

		return nil
	})
	if err != nil {
		t.Logf("JobRead after the failed read = %v", err)
	}

	if readErr == nil || found || ns != "" {
		t.Fatalf("UnitNamespace = %q, %t, %v; want an error and no unit", ns, found, readErr)
	}

	if !errors.Is(readErr, job.ErrInvalid) || !errors.Is(readErr, job.ErrUnitOutsideFence) {
		t.Errorf("UnitNamespace error = %v, want job.ErrInvalid and job.ErrUnitOutsideFence", readErr)
	}

	if _, ok := errors.AsType[*pgconn.PgError](readErr); ok {
		t.Errorf("UnitNamespace error = %v, want no driver error in the error chain", readErr)
	}
}

// setFreshSettingOff makes the job store read the setting freshAuthEnabled as
// off, which is its default. The store fails closed with no resolver, so the
// suite sets one that answers that no fresh step is required.
func setFreshSettingOff(t *testing.T, j postgres.JobStore) {
	t.Helper()

	r, ok := j.(interface {
		SetFreshResolver(r jobstore.FreshResolver)
	})
	if !ok {
		t.Fatalf("the job store %T has no fresh resolver", j)
	}

	r.SetFreshResolver(func(*string) (bool, error) { return false, nil })
}

func TestRecorderConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	jobtest.RunRecorder(t, func(t *testing.T) jobtest.RecorderHarness {
		t.Helper()

		r := newRecorderHarness(t, base)
		r.h.OnStored = func(t *testing.T, item history.ItemRef, expiresAt time.Time) {
			t.Helper()

			table := map[secret.ItemKind]string{secret.ItemKindPlan: "job_plans", secret.ItemKindJobLog: "job_logs"}

			var got int64

			err := postgres.Pool(r.store).QueryRow(t.Context(),
				`SELECT expires_at_ms FROM `+table[item.Kind]+` WHERE id = $1`, item.Item).Scan(&got)
			if err != nil || got != expiresAt.UnixMilli() {
				t.Fatalf("end of the period of %s = %d, %v, want %d", item.Item, got, err, expiresAt.UnixMilli())
			}
		}

		return r.h
	})
}

func TestArtifactSweepConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	jobtest.RunArtifactSweep(t, func(t *testing.T) jobtest.ArtifactSweepHarness {
		t.Helper()

		r := newRecorderHarness(t, base)

		return jobtest.ArtifactSweepHarness{
			RecorderHarness: r.h, Names: r.names, Clock: r.store, Audit: r.store,
			DamageCursor: func(t *testing.T) {
				t.Helper()

				// The row holds a place that is not a job ID, past the check
				// of the store.
				const q = `INSERT INTO job_artifact_sweep_cursor (id, after_job_id, updated_at_ms) ` +
					`VALUES (1, '../not-a-job', 0) ON CONFLICT (id) DO UPDATE SET after_job_id = '../not-a-job'`
				if _, err := postgres.Pool(r.store).Exec(t.Context(), q); err != nil {
					t.Fatalf("damage the place of the walk: %v", err)
				}
			},
		}
	})
}

// recorderStores are the recorder harness over a fresh store and the job store
// of that store, which serves the artifact names.
type recorderStores struct {
	h     jobtest.RecorderHarness
	names job.ArtifactKeyStore
	store *postgres.Store
}

// newRecorderHarness returns the recorder harness over a fresh store, with
// the job store that serves the artifact names.
func newRecorderHarness(t *testing.T, base string) recorderStores {
	t.Helper()

	return newRecorderHarnessOf(t, base, jobtest.NewRecorderHarness)
}

// newRecorderHarnessOf is newRecorderHarness with the function that builds
// the harness over the stores, so a test can set the retention periods.
func newRecorderHarnessOf(
	t *testing.T, base string, build func(*testing.T, jobtest.RecorderParts) jobtest.RecorderHarness,
) recorderStores {
	t.Helper()

	s := open(t, base)
	j := s.Jobs()
	ops := s.DurableOperationsPort()
	d := &jobDomain{s: s}

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if err := blobs.Close(); err != nil {
			t.Errorf("close blob store: %v", err)
		}
	})

	h := build(t, jobtest.RecorderParts{
		Harness: jobtest.Harness{
			Jobs:       j,
			Durable:    ops,
			Freezes:    j,
			Namespaces: s,
			Claimer:    allowApplyClaimer(t, j, ops, s),
			Domain:     d,
			WriteState: d.WriteState(),
			FailAudit:  nil,
			Claims:     nil,
			AgeJob:     nil,
			Outbox:     nil,
			KeyRecords: nil,
			Classes:    nil,
			Classify:   nil,
			Tokens:     nil,
		},
		Records:  j,
		ItemKeys: s,
		Blobs:    blobs,
		Wrapper:  nil,
	})

	return recorderStores{h: h, names: j, store: s}
}

func TestJobBackupKeepsTheDefaultedValues(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL job backup test", envURL)
	}

	storetest.RunJobBackup(t, func(t *testing.T) storetest.JobBackup {
		t.Helper()

		s := open(t, base)

		return storetest.JobBackup{
			Store:            s,
			Jobs:             s.Jobs(),
			Domain:           &jobDomain{s: s},
			Namespaces:       s,
			BeforeSwapCommit: s.BeforeSwapCommitForTest,
		}
	})
}

func TestJobInventoryRestore(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL job restore test", envURL)
	}

	r := newRecorderHarness(t, base)
	dst := open(t, base)
	storetest.RunJobInventoryRestore(t, r.h.Harness, r.store, dst, dst.Jobs())
}

func TestJobRestoreIsReconciled(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL job restore test", envURL)
	}

	storetest.RunJobRestoreReconcile(t, func(t *testing.T) (storetest.JobBackup, storetest.JobBackup) {
		t.Helper()

		src := open(t, base)
		dst := open(t, base)

		return storetest.JobBackup{
				Store:            src,
				Jobs:             src.Jobs(),
				Domain:           &jobDomain{s: src},
				Namespaces:       src,
				BeforeSwapCommit: src.BeforeSwapCommitForTest,
			},
			storetest.JobBackup{
				Store:            dst,
				Jobs:             dst.Jobs(),
				Domain:           &jobDomain{s: dst},
				Namespaces:       dst,
				BeforeSwapCommit: dst.BeforeSwapCommitForTest,
			}
	})
}

// TestJobRestoreEnds proves that no job of a backup changes real resources
// after a restore without a new act of a person.
func TestJobRestoreEnds(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL test of the restored jobs", envURL)
	}

	storetest.RunJobRestoreEnd(t, func(t *testing.T) storetest.JobBackup {
		t.Helper()

		s := open(t, base)

		return storetest.JobBackup{
			Store:            &backupStore{Store: s, url: "", t: t},
			Jobs:             s.Jobs(),
			Domain:           &jobDomain{s: s},
			Namespaces:       s,
			BeforeSwapCommit: s.BeforeSwapCommitForTest,
		}
	})
}

// TestRecorderAppliesTheConfiguredLogRetention proves that the expiry of a
// log version is its creation time plus the job log period that the recorder
// got: two days here, not the default.
func TestRecorderAppliesTheConfiguredLogRetention(t *testing.T) {
	t.Parallel()

	const period = 48 * time.Hour

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL recorder retention test", envURL)
	}

	rs := newRecorderHarnessOf(t, base, func(t *testing.T, parts jobtest.RecorderParts) jobtest.RecorderHarness {
		t.Helper()

		return jobtest.NewRecorderHarnessWithRetention(
			t, parts, history.RetentionSettings{Plan: history.DefaultRetention, JobLog: period},
		)
	})

	times := jobtest.LogExpiry(t, rs.h)
	if got := times.ExpiresAt.Sub(times.CreatedAt); got != period {
		t.Fatalf("log expiry - creation = %s, want %s", got, period)
	}
}

func TestJobCancelRollback(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}
	jobtest.RunCancelRollback(t, func(t *testing.T) jobtest.CancelFault {
		t.Helper()
		r := newRecorderHarness(t, base)
		exec := func(q string) {
			t.Helper()
			if err := r.store.ExecForTest(t.Context(), q); err != nil {
				t.Fatalf("change the job fault: %v", err)
			}
		}

		return jobtest.CancelFault{
			Harness: r.h.Harness,
			Fail: func() {
				exec(`CREATE FUNCTION fail_job() RETURNS trigger LANGUAGE plpgsql AS
$$ BEGIN RAISE EXCEPTION 'forced job failure'; END $$`)
				exec(`CREATE TRIGGER fail_job AFTER UPDATE ON jobs
FOR EACH ROW EXECUTE FUNCTION fail_job()`)
			},
			Restore: func() { exec("DROP TRIGGER fail_job ON jobs") },
		}
	})
}
