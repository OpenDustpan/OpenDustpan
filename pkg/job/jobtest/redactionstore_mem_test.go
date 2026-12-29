package jobtest_test

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/jobexpiry"
	"opendustpan.org/opendustpan/internal/jobexpiry/jobexpirytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// TestMemRedactionStore runs the conformance suite of job.RedactionStore
// against the reference adapter in memory.
func TestMemRedactionStore(t *testing.T) {
	t.Parallel()

	jobtest.RunRedactionStore(t, func(*testing.T) jobtest.RedactionStoreFixture {
		return newMemRedactionStore()
	})
}

// TestMemExpiryStore runs the conformance suite of jobexpiry.Store against the
// reference adapter in memory.
func TestMemExpiryStore(t *testing.T) {
	t.Parallel()

	jobexpirytest.Run(t, func(*testing.T) jobexpirytest.Fixture {
		return newMemRedactionStore()
	})
}

// memRedactionStore is the reference adapter of job.RedactionStore. It shares
// the namespaces, the item keys and the audit log with memArtifacts, and one
// mutex stands for the transaction. It holds the jobs, each with one step.
type memRedactionStore struct {
	*memArtifacts

	jobs  map[job.ID]job.Job
	jobNS map[job.ID]namespace.Name
	// reserved holds the job of each reserved version that no commit made
	// current. The job read does not show these versions.
	reserved map[string]job.ID
	// planRows holds the plan row of each plan, with the job of the plan. The row
	// is a copy of the plan of the job, as the plan row of an adapter is.
	planRows map[string]memPlanRow
}

// memPlanRow is the plan row of the reference adapter: the plan and its job.
type memPlanRow struct {
	plan job.PlanRef
	job  job.ID
}

func newMemRedactionStore() *memRedactionStore {
	return &memRedactionStore{
		memArtifacts: newMemArtifacts(secret.ItemKindJobLog),
		jobs:         map[job.ID]job.Job{},
		jobNS:        map[job.ID]namespace.Name{},
		reserved:     map[string]job.ID{},
		planRows:     map[string]memPlanRow{},
	}
}

// SeedPlan implements jobtest.RedactionStoreFixture. It stores the job id with
// one plan phase that holds a copy of plan, the plan row, and the item key
// record of the plan.
func (m *memRedactionStore) SeedPlan(
	t *testing.T, ns namespace.Name, id job.ID, state job.State, plan job.PlanRef,
) {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	unit := history.Unit{Namespace: ns, Tool: "opentofu", ID: "unt-store"}

	ref, err := job.PlanItem(unit, plan.ID).KeyRef()
	if err != nil {
		t.Fatalf("key ref: %v", err)
	}

	m.keys[ref] = secret.ItemKey{
		CreatedAt: plan.CreatedAt, ShreddedAt: time.Time{}, Ref: ref, ID: plan.ItemKey, WrapperID: "builtin-1",
		Blob: secret.ItemKeyBlobInfo{MD5: [16]byte{1}, Size: 1, Version: 1, Attempt: "abcdefghij0123456789"},
	}

	inJob := plan

	var phase job.Phase
	phase.Kind = job.PhasePlan
	phase.Plan = &inJob

	var j job.Job
	j.ID = id
	j.State = state
	j.Phases = []job.Phase{phase}

	m.jobs[id] = j
	m.jobNS[id] = ns
	m.planRows[plan.ID] = memPlanRow{plan: plan, job: id}
}

// PlanRecord implements jobtest.RedactionStoreFixture.
func (m *memRedactionStore) PlanRecord(t *testing.T, _ namespace.Name, id string) job.PlanRef {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	row, ok := m.planRows[id]
	if !ok {
		t.Fatalf("plan row %s is not stored", id)
	}

	return row.plan
}

// redactKeyTx is the item key transaction of the reference adapter. The caller
// holds the lock, so its methods do not lock.
type redactKeyTx struct {
	m   *memArtifacts
	now func() time.Time
}

// CreateItemKey stores the record of p unless a record for its item exists.
func (tx redactKeyTx) CreateItemKey(_ context.Context, p secret.PreparedItemKey) (secret.ItemKey, error) {
	k := p.Record()

	if stored, ok := tx.m.keys[k.Ref]; ok {
		if stored.Shredded() {
			return stored, secret.ErrShredded
		}

		return stored, fmt.Errorf("%w: item key of %s exists", job.ErrConflict, k.Ref.Item)
	}

	if err := secret.CheckAttemptDeadline(p.Deadline(), tx.now()); err != nil {
		return secret.ItemKey{}, err
	}

	if err := secret.CheckAttemptStarted(p.Started(), tx.now()); err != nil {
		return secret.ItemKey{}, err
	}

	tx.m.keys[k.Ref] = k

	return k, nil
}

// GetItemKey reads the record of ref.
func (tx redactKeyTx) GetItemKey(_ context.Context, ref secret.ItemRef) (secret.ItemKey, error) {
	k, ok := tx.m.keys[ref]

	switch {
	case !ok:
		return secret.ItemKey{}, secret.ErrKeyNotFound
	case k.Shredded():
		return k, secret.ErrShredded
	default:
		return k, nil
	}
}

// SeedJob implements jobtest.RedactionStoreFixture. It stores the job id with
// one step, whose current version is the last of versions, and an item key
// record for each version.
func (m *memRedactionStore) SeedJob(t *testing.T, ns namespace.Name, id job.ID, versions []job.LogRef) {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	unit := history.Unit{Namespace: ns, Tool: "opentofu", ID: "unt-store"}
	at := time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC)

	for i := range versions {
		ref, err := job.LogItem(unit, versions[i].ID).KeyRef()
		if err != nil {
			t.Fatalf("key ref: %v", err)
		}

		m.keys[ref] = secret.ItemKey{
			CreatedAt: at, ShreddedAt: time.Time{}, Ref: ref, ID: versions[i].ItemKey, WrapperID: "builtin-1",
			Blob: secret.ItemKeyBlobInfo{MD5: [16]byte{1}, Size: 1, Version: 1, Attempt: "abcdefghij0123456789"},
		}
	}

	last := versions[len(versions)-1]

	var step job.StepRecord
	step.Name = "plan"
	step.Token = 1
	step.ExitCode = 0
	step.StartedAt = at
	step.FinishedAt = at
	step.Log = &last
	step.Earlier = versions[:len(versions)-1]

	var phase job.Phase
	phase.Steps = []job.StepRecord{step}

	var j job.Job
	j.ID = id
	j.Phases = []job.Phase{phase}

	m.jobs[id] = j
	m.jobNS[id] = ns
}

// SeedProxyLog implements jobtest.RedactionStoreFixture.
func (m *memRedactionStore) SeedProxyLog(t *testing.T, ns namespace.Name, id job.ID, version job.LogRef) {
	t.Helper()

	m.SeedJob(t, ns, id, []job.LogRef{version})

	m.mu.Lock()
	defer m.mu.Unlock()

	j := m.jobs[id]
	j.Phases[0].Steps = nil
	j.Phases[0].ProxyLogs = []job.ProxyLog{jobtest.SeededProxyLog(version)}
	m.jobs[id] = j
}

// isProxyLog reports whether the log version id is a proxy log of j.
func isProxyLog(j *job.Job, id string) bool {
	return stepOf(j) == nil && job.LogVersionOf(j, id) != nil
}

// Job implements jobtest.RedactionStoreFixture.
func (m *memRedactionStore) Job(t *testing.T, id job.ID) job.Job {
	t.Helper()

	m.mu.Lock()
	defer m.mu.Unlock()

	j, ok := m.jobs[id]
	if !ok {
		t.Fatalf("job %s is not stored", id)
	}

	return j
}

// ReserveLogVersion implements job.RedactionStore. It checks the rules of the
// port before it changes anything. The reserved version is in m.reserved only,
// so the job read does not show it.
func (m *memRedactionStore) ReserveLogVersion(ctx context.Context, p job.LogVersionReserve) (job.LogRef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(p.Fence); err != nil {
		return job.LogRef{}, err
	}

	j, ok := m.jobs[p.Job]
	if !ok || m.jobNS[p.Job] != p.Namespace {
		return job.LogRef{}, job.ErrNotFound
	}

	if err := checkReserveRequest(&p); err != nil {
		return job.LogRef{}, err
	}

	if cur, retry, err := replaceableCurrent(&j, p.From); err != nil || retry {
		return cur, err
	}

	if _, taken := m.reserved[p.ID]; taken {
		return job.LogRef{}, fmt.Errorf("%w: log version %s is reserved", job.ErrConflict, p.ID)
	}

	if _, stored := m.versionAnyLocked(p.ID); stored {
		return job.LogRef{}, fmt.Errorf("%w: log version %s is stored", job.ErrConflict, p.ID)
	}

	k, err := redactKeyTx{m: m.memArtifacts, now: time.Now}.CreateItemKey(ctx, p.Key)
	if err != nil {
		return job.LogRef{}, fmt.Errorf("item key of %s: %w", p.ID, err)
	}

	m.reserved[p.ID] = p.Job

	return job.LogRef{
		ID: p.ID, ItemKey: k.ID, Version: 0, Chunks: 0, SHA256: "", Size: 0, CreatedAt: time.Time{},
		ClosedAt: time.Time{}, ExpiresAt: time.Time{}, RedactedAt: time.Time{}, ReplacedBy: "", Matches: 0,
		Replaces: p.From,
	}, nil
}

// checkReserveRequest returns ErrInvalid when the next ID of p is p.From or has
// no prefix of a log version, or when p.Key is not the key of that ID.
func checkReserveRequest(p *job.LogVersionReserve) error {
	if p.ID == p.From || !strings.HasPrefix(p.ID, job.LogVersionIDPrefix) {
		return fmt.Errorf("%w: next version %q", job.ErrInvalid, p.ID)
	}

	unit := history.Unit{Namespace: p.Namespace, Tool: "opentofu", ID: "unt-store"}

	wantRef, err := job.LogItem(unit, p.ID).KeyRef()
	if err != nil {
		return fmt.Errorf("%w: %w", job.ErrInvalid, err)
	}

	if err = p.Key.CheckItem(wantRef); err != nil {
		return fmt.Errorf("%w: %w", job.ErrInvalid, err)
	}

	return nil
}

// stepOf returns the step of j that holds a current log version, and nil when j
// has no such step.
func stepOf(j *job.Job) *job.StepRecord {
	if len(j.Phases) == 0 || len(j.Phases[0].Steps) == 0 || j.Phases[0].Steps[0].Log == nil {
		return nil
	}

	return &j.Phases[0].Steps[0]
}

// replaceableCurrent checks the current version of the step of j against the
// version from. It returns the current version and true for a retry (the
// current version replaces from already), the error for a version that is not
// replaceable, and false with no error when from is current and replaceable.
func replaceableCurrent(j *job.Job, from string) (job.LogRef, bool, error) {
	var none job.LogRef

	if isProxyLog(j, from) {
		return none, false, fmt.Errorf("%w: log version %s is a proxy log", job.ErrInvalid, from)
	}

	step := stepOf(j)
	if step == nil {
		return none, false, job.ErrNotFound
	}

	cur := step.Log

	switch {
	case cur.ID != from && cur.Replaces == from:
		return *cur, true, nil
	case cur.ID != from && job.LogVersionOf(j, from) != nil:
		return job.LogRef{}, false, fmt.Errorf("%w: version %s is not the current version", job.ErrConflict, from)
	case cur.ID != from:
		return job.LogRef{}, false, job.ErrNotFound
	case cur.ClosedAt.IsZero():
		return job.LogRef{}, false, fmt.Errorf("%w: log version %s is open", history.ErrInProgress, from)
	case !cur.RedactedAt.IsZero():
		return job.LogRef{}, false, fmt.Errorf("%w: log version %s", history.ErrRedacted, from)
	default:
		return none, false, nil
	}
}

// checkCommitShape returns ErrInvalid when c.Next is open or redacted, when the
// chunk rows are not as many as c.Next.Chunks, or when a row is not confirmed
// or names a blob that is not a log blob of the job.
func checkCommitShape(c *job.LogVersionCommit) error {
	if len(c.Chunks) != c.Next.Chunks {
		return fmt.Errorf("%w: %d chunk rows for %d chunks", job.ErrInvalid, len(c.Chunks), c.Next.Chunks)
	}

	if c.Next.ClosedAt.IsZero() {
		return fmt.Errorf("%w: log version %s is open", job.ErrInvalid, c.Next.ID)
	}

	if !c.Next.RedactedAt.IsZero() {
		return fmt.Errorf("%w: log version %s is redacted", job.ErrInvalid, c.Next.ID)
	}

	prefix := "job/" + string(c.Job) + "/log/"
	for i := range c.Chunks {
		if !c.Chunks[i].Confirmed || !strings.HasPrefix(c.Chunks[i].BlobKey, prefix) {
			return fmt.Errorf("%w: chunk %d", job.ErrInvalid, i)
		}

		if len(c.Stored) != len(c.Chunks) || c.Stored[i].Size <= 0 || c.Stored[i].MD5 == [16]byte{} {
			return fmt.Errorf("%w: stored bytes of chunk %d", job.ErrInvalid, i)
		}
	}

	return nil
}

// checkCommitLocked checks a commit: the blobs, the reserve, the item key and
// the current version cur of the step. The caller holds the lock.
func checkCommitLocked(m *memRedactionStore, c *job.LogVersionCommit, cur *job.LogRef) error {
	if err := checkCommitShape(c); err != nil {
		return err
	}

	if m.reserved[c.Next.ID] != c.Job {
		return fmt.Errorf("%w: log version %s is not reserved for job %s", job.ErrTransition, c.Next.ID, c.Job)
	}

	unit := history.Unit{Namespace: c.Namespace, Tool: "opentofu", ID: "unt-store"}

	ref, err := job.LogItem(unit, c.Next.ID).KeyRef()
	if err != nil {
		return fmt.Errorf("key ref of %s: %w", c.Next.ID, err)
	}

	if k, found := m.keys[ref]; !found || k.ID != c.Next.ItemKey {
		return fmt.Errorf("%w: log version %s names another item key", job.ErrTransition, c.Next.ID)
	}

	if cur.ID != c.From {
		return fmt.Errorf("%w: log version %s is not the current version", job.ErrTransition, c.From)
	}

	if !cur.RedactedAt.IsZero() {
		return fmt.Errorf("%w: log version %s", history.ErrRedacted, c.From)
	}

	return nil
}

// CommitLogVersion implements job.RedactionStore.
func (m *memRedactionStore) CommitLogVersion(_ context.Context, c job.LogVersionCommit) (job.LogRef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(c.Fence); err != nil {
		return job.LogRef{}, err
	}

	j, ok := m.jobs[c.Job]
	if !ok || m.jobNS[c.Job] != c.Namespace {
		return job.LogRef{}, job.ErrNotFound
	}

	if c.Next.Replaces != c.From || !strings.HasPrefix(c.Next.ID, job.LogVersionIDPrefix) {
		return job.LogRef{}, fmt.Errorf("%w: next version %q replaces %q, not %q", job.ErrInvalid, c.Next.ID,
			c.Next.Replaces, c.From)
	}

	if isProxyLog(&j, c.From) {
		return job.LogRef{}, fmt.Errorf("%w: log version %s is a proxy log", job.ErrInvalid, c.From)
	}

	step := stepOf(&j)
	if step == nil {
		return job.LogRef{}, job.ErrNotFound
	}

	if step.Log.ID == c.Next.ID {
		return *step.Log, nil
	}

	if err := checkCommitLocked(m, &c, step.Log); err != nil {
		return job.LogRef{}, err
	}

	next := c.Next

	delete(m.reserved, next.ID)

	step.Earlier = append(step.Earlier, *step.Log)
	step.Log = &next
	m.jobs[c.Job] = j

	return next, nil
}

// ListExpired implements jobexpiry.Store.
func (m *memRedactionStore) ListExpired(_ context.Context, q jobexpiry.Query) ([]jobexpiry.Item, error) {
	if (q.Kind != secret.ItemKindPlan && q.Kind != secret.ItemKindJobLog) || q.Now.IsZero() ||
		q.Limit < 1 || q.Limit > 1000 {
		return nil, job.ErrInvalid
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var out []jobexpiry.Item

	m.eachItemLocked(q.Kind, func(ns namespace.Name, id string, expires time.Time) {
		item := jobexpiry.Item{ID: id, ExpiresMs: expires.UnixMilli()}
		if ns == q.Namespace && !expires.After(q.Now) && compareExpired(item, q.After) > 0 {
			out = append(out, item)
		}
	})

	slices.SortFunc(out, compareExpired)

	return out[:min(len(out), q.Limit)], nil
}

// EndJob implements jobexpirytest.Fixture.
func (m *memRedactionStore) EndJob(_ *testing.T, id job.ID) {
	m.mu.Lock()
	defer m.mu.Unlock()

	j := m.jobs[id]
	j.State = job.StateFailed
	m.jobs[id] = j
}

// compareExpired is the order of jobexpiry.Store.ListExpired.
func compareExpired(a, b jobexpiry.Item) int {
	return cmp.Or(cmp.Compare(a.ExpiresMs, b.ExpiresMs), cmp.Compare(a.ID, b.ID))
}

// RedactItem implements job.RedactionStore for a log version and for a plan. It
// follows the rules of history.Redactor.Redact.
func (m *memRedactionStore) RedactItem(
	_ context.Context, r history.Redaction, targets []string, e audit.Entry, f namespace.Fence,
) (history.Redaction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(f); err != nil {
		return history.Redaction{}, err
	}

	if r.Item.Kind == secret.ItemKindPlan {
		return m.redactPlanLocked(r, targets, e, f)
	}

	hit, found := m.versionLocked(f.Namespace, r.Item.Item)
	if !found {
		return history.Redaction{}, history.ErrItemNotFound
	}

	if stored, findErr := m.redactionOfLocked(r.Item); findErr == nil {
		return stored, history.ErrRedacted
	}

	if err := job.CheckLogRedaction(hit.ref, hit.state, hit.current, r.Cause); err != nil {
		return history.Redaction{}, err
	}

	if err := r.Validate(); err != nil {
		return history.Redaction{}, err
	}

	e.At = r.At
	if err := e.Validate(); err != nil {
		return history.Redaction{}, fmt.Errorf("audit entry: %w", err)
	}

	ref, err := r.Item.KeyRef()
	if err != nil {
		return history.Redaction{}, err
	}

	k, ok := m.keys[ref]
	if !ok {
		return history.Redaction{}, secret.ErrKeyNotFound
	}

	if !k.Shredded() {
		k.ShreddedAt = r.At
		m.keys[ref] = k
	}

	e.Hash = m.appendEntryLocked(e, f)
	r.AuditHash = e.Hash
	r.Targets = newShredTargets(targets, r.At)
	m.redactions[r.ID] = r

	return r, nil
}

// redactPlanLocked redacts the plan of r.Item with the rule of
// job.CheckPlanRedaction. The caller holds the lock and has checked the fence.
func (m *memRedactionStore) redactPlanLocked(
	r history.Redaction, targets []string, e audit.Entry, f namespace.Fence,
) (history.Redaction, error) {
	row, found := m.planRows[r.Item.Item]
	if !found || m.jobNS[row.job] != f.Namespace || r.Item.Unit.ID != "unt-store" {
		return history.Redaction{}, history.ErrItemNotFound
	}

	if stored, findErr := m.redactionOfLocked(r.Item); findErr == nil {
		return stored, history.ErrRedacted
	}

	j := m.jobs[row.job]
	if err := job.CheckPlanRedaction(j.State); err != nil {
		return history.Redaction{}, err
	}

	if err := r.Validate(); err != nil {
		return history.Redaction{}, err
	}

	e.At = r.At
	if err := e.Validate(); err != nil {
		return history.Redaction{}, fmt.Errorf("audit entry: %w", err)
	}

	if err := m.shredLocked(r.Item, r.At); err != nil {
		return history.Redaction{}, err
	}

	row.plan.RedactedAt = r.At
	m.planRows[r.Item.Item] = row

	if inJob := j.Phases[0].Plan; inJob != nil && inJob.ID == row.plan.ID {
		inJob.RedactedAt = r.At
	}

	e.Hash = m.appendEntryLocked(e, f)
	r.AuditHash = e.Hash
	r.Targets = newShredTargets(targets, r.At)
	m.redactions[r.ID] = r

	return r, nil
}

// shredLocked marks the item key of item shredded at at. A key that is shredded
// already keeps its first time. The caller holds the lock.
func (m *memRedactionStore) shredLocked(item history.ItemRef, at time.Time) error {
	ref, err := item.KeyRef()
	if err != nil {
		return fmt.Errorf("key ref: %w", err)
	}

	k, ok := m.keys[ref]
	if !ok {
		return secret.ErrKeyNotFound
	}

	if !k.Shredded() {
		k.ShreddedAt = at
		m.keys[ref] = k
	}

	return nil
}

// versionHit is a log version that versionLocked found, and whether it is the
// current version of its step.
type versionHit struct {
	ref     *job.LogRef
	state   job.State
	current bool
}

// versionLocked returns the log version with the ID id, and false when no job
// of the namespace ns holds it. The caller holds the lock.
func (m *memRedactionStore) versionLocked(ns namespace.Name, id string) (versionHit, bool) {
	for jid := range m.jobs {
		if m.jobNS[jid] != ns {
			continue
		}

		j := m.jobs[jid]
		for i := range j.Phases {
			if hit, ok := phaseVersion(&j.Phases[i], id); ok {
				hit.state = j.State

				return hit, true
			}
		}
	}

	return versionHit{ref: nil, state: "", current: false}, false
}

// phaseVersion returns the log version with the ID id in the proxy logs and the
// steps of p, with no state, and false when p does not hold it.
func phaseVersion(p *job.Phase, id string) (versionHit, bool) {
	for _, l := range proxyVersions(p) {
		if l.ID == id {
			return versionHit{ref: l, state: "", current: true}, true
		}
	}

	for k := range p.Steps {
		if hit, ok := stepVersion(&p.Steps[k], id); ok {
			return hit, true
		}
	}

	return versionHit{ref: nil, state: "", current: false}, false
}

// versionAnyLocked returns the log version with the ID id of any job of any
// namespace, and false when no job holds it. The caller holds the lock.
func (m *memRedactionStore) versionAnyLocked(id string) (versionHit, bool) {
	for jid := range m.jobs {
		hit, ok := m.versionLocked(m.jobNS[jid], id)
		if ok {
			return hit, true
		}
	}

	return versionHit{ref: nil, state: "", current: false}, false
}

// stepVersion returns the version with the ID id of the step s, and false when
// s holds no such version.
func stepVersion(s *job.StepRecord, id string) (versionHit, bool) {
	if s.Log != nil && s.Log.ID == id {
		return versionHit{ref: s.Log, state: "", current: true}, true
	}

	for e := range s.Earlier {
		if s.Earlier[e].ID == id {
			return versionHit{ref: &s.Earlier[e], state: "", current: false}, true
		}
	}

	return versionHit{ref: nil, state: "", current: false}, false
}

// eachItemLocked calls fn with each plan of an ended job, or with each log version
// that a job names, that has no redaction. The caller holds the lock.
func (m *memRedactionStore) eachItemLocked(
	kind secret.ItemKind, fn func(ns namespace.Name, id string, expires time.Time),
) {
	if kind == secret.ItemKindJobLog {
		m.eachLogLocked(fn)

		return
	}

	for id := range m.planRows {
		row := m.planRows[id]
		if m.jobs[row.job].State.Terminal() && row.plan.RedactedAt.IsZero() {
			fn(m.jobNS[row.job], id, row.plan.ExpiresAt)
		}
	}
}

// eachLogLocked calls fn with each log version that a job names and that has no
// redaction. The caller holds the lock.
func (m *memRedactionStore) eachLogLocked(fn func(ns namespace.Name, id string, expires time.Time)) {
	for id := range m.jobs {
		j := m.jobs[id]

		for _, v := range versionsOf(&j) {
			_, err := m.redactionOfLocked(job.LogItem(
				history.Unit{Namespace: m.jobNS[id], Tool: "opentofu", ID: "unt-store"}, v.ID,
			))
			if err != nil {
				fn(m.jobNS[id], v.ID, v.ExpiresAt)
			}
		}
	}
}

// proxyVersions returns the log versions of the proxy logs of p.
func proxyVersions(p *job.Phase) []*job.LogRef {
	var out []*job.LogRef

	for i := range p.ProxyLogs {
		if l := p.ProxyLogs[i].Log; l != nil {
			out = append(out, l)
		}
	}

	return out
}

// versionsOf returns the log versions that j names.
func versionsOf(j *job.Job) []*job.LogRef {
	var out []*job.LogRef

	for i := range j.Phases {
		out = append(out, proxyVersions(&j.Phases[i])...)

		for k := range j.Phases[i].Steps {
			s := &j.Phases[i].Steps[k]
			if s.Log != nil {
				out = append(out, s.Log)
			}

			for e := range s.Earlier {
				out = append(out, &s.Earlier[e])
			}
		}
	}

	return out
}
