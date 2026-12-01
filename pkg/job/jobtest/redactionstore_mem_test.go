package jobtest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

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
}

func newMemRedactionStore() *memRedactionStore {
	return &memRedactionStore{
		memArtifacts: newMemArtifacts(secret.ItemKindJobLog),
		jobs:         map[job.ID]job.Job{},
		jobNS:        map[job.ID]namespace.Name{},
		reserved:     map[string]job.ID{},
	}
}

// redactKeyTx is the item key transaction of the reference adapter. The caller
// holds the lock, so its methods do not lock.
type redactKeyTx struct {
	m *memArtifacts
}

// CreateItemKey implements secret.ItemKeyTx.
func (tx redactKeyTx) CreateItemKey(_ context.Context, k secret.ItemKey) (secret.ItemKey, error) {
	if stored, ok := tx.m.keys[k.Ref]; ok {
		if stored.Shredded() {
			return stored, secret.ErrShredded
		}

		return stored, nil
	}

	tx.m.keys[k.Ref] = k

	return k, nil
}

// GetItemKey implements secret.ItemKeyTx.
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

// GetNamespace implements secret.ItemKeyTx.
func (tx redactKeyTx) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	ns, ok := tx.m.namespaces[name]
	if !ok {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return ns, nil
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

	if p.ID == p.From || !strings.HasPrefix(p.ID, job.LogVersionIDPrefix) {
		return job.LogRef{}, fmt.Errorf("%w: next version %q", job.ErrInvalid, p.ID)
	}

	if cur, retry, err := replaceableCurrent(&j, p.From); err != nil || retry {
		return cur, err
	}

	if _, taken := m.reserved[p.ID]; taken {
		return job.LogRef{}, fmt.Errorf("%w: log version %s is reserved", job.ErrConflict, p.ID)
	}

	k, err := p.NewKey(ctx, redactKeyTx{m: m.memArtifacts}, p.Ref, p.Fence)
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

// replaceableCurrent checks the current version of the step of j against the
// version from. It returns the current version and true for a retry (the
// current version replaces from already), the error for a version that is not
// replaceable, and false with no error when from is current and replaceable.
func replaceableCurrent(j *job.Job, from string) (job.LogRef, bool, error) {
	cur := j.Phases[0].Steps[0].Log

	var none job.LogRef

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

// checkCommitLocked checks a commit: the blobs, the reserve, the item key and
// the current version cur of the step. The caller holds the lock.
func checkCommitLocked(m *memRedactionStore, c *job.LogVersionCommit, cur *job.LogRef) error {
	prefix := "job/" + string(c.Job) + "/log/"
	for i := range c.Chunks {
		if !c.Chunks[i].Confirmed || !strings.HasPrefix(c.Chunks[i].BlobKey, prefix) {
			return fmt.Errorf("%w: chunk %d", job.ErrInvalid, i)
		}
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

	step := &j.Phases[0].Steps[0]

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

// RedactItem implements job.RedactionStore for a log version. It follows the
// rules of history.Redactor.Redact.
func (m *memRedactionStore) RedactItem(
	_ context.Context, r history.Redaction, targets []string, e audit.Entry, f namespace.Fence,
) (history.Redaction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.fenced(f); err != nil {
		return history.Redaction{}, err
	}

	hit, found := m.versionLocked(r.Item.Item)
	if !found {
		return history.Redaction{}, history.ErrItemNotFound
	}

	if stored, findErr := m.redactionOfLocked(r.Item); findErr == nil {
		return stored, history.ErrRedacted
	}

	if err := job.CheckLogRedaction(hit.ref, hit.current, r.Cause); err != nil {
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
	r.Targets = newShredTargets(targets)
	m.redactions[r.ID] = r

	return r, nil
}

// versionHit is a log version that versionLocked found, and whether it is the
// current version of its step.
type versionHit struct {
	ref     *job.LogRef
	current bool
}

// versionLocked returns the log version with the ID id, and false when no job
// holds it. The caller holds the lock.
func (m *memRedactionStore) versionLocked(id string) (versionHit, bool) {
	for jid := range m.jobs {
		j := m.jobs[jid]
		for i := range j.Phases {
			for k := range j.Phases[i].Steps {
				if hit, ok := stepVersion(&j.Phases[i].Steps[k], id); ok {
					return hit, true
				}
			}
		}
	}

	return versionHit{ref: nil, current: false}, false
}

// stepVersion returns the version with the ID id of the step s, and false when
// s holds no such version.
func stepVersion(s *job.StepRecord, id string) (versionHit, bool) {
	if s.Log != nil && s.Log.ID == id {
		return versionHit{ref: s.Log, current: true}, true
	}

	for e := range s.Earlier {
		if s.Earlier[e].ID == id {
			return versionHit{ref: &s.Earlier[e], current: false}, true
		}
	}

	return versionHit{ref: nil, current: false}, false
}
