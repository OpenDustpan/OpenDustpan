package trustruletest

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/trustrule"
)

// errIssueRefused is the error of an issue check that refuses the write.
var errIssueRefused = errors.New("the issue check refused the write")

func issueCheckCases() []suiteCase {
	return []suiteCase{
		{"CreateRefusesANilIssueCheck", testCreateNilCheck},
		{"CreateReturnsTheIssueCheckErrorAndStoresNothing", testCreateCheckRefuses},
		{"UpdateRefusesANilIssueCheck", testUpdateNilCheck},
		{"UpdateReturnsTheIssueCheckErrorAndKeepsTheRule", testUpdateCheckRefuses},
	}
}

// errNoReads is the read error of an issue check that got no reads.
var errNoReads = errors.New("the issue check got no reads")

// refusingCheck is an issue check that reads the principal p with the reads
// of the write transaction, keeps the error of the read, and refuses.
type refusingCheck struct {
	p    string
	read error
}

func (c *refusingCheck) check(ctx context.Context, r access.ReachReads) error {
	if r == nil {
		c.read = errNoReads

		return errIssueRefused
	}

	_, c.read = r.GetPrincipal(ctx, c.p)

	return errIssueRefused
}

func testCreateNilCheck(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	r := newRule(nsAcme, "deploy", workload(t, h, nsAcme))

	err := h.Store.Create(
		t.Context(),
		r,
		trustrule.Write{Fence: fence, Entry: auditEntry(nsAcme, "create", r.ID), Check: nil},
	)
	if !errors.Is(err, trustrule.ErrInvalid) {
		t.Fatalf("create with no issue check = %v, want ErrInvalid", err)
	}

	mustBeGone(t, h, nsAcme, r.ID)

	if got := auditCount(t, h, nsAcme); got != 0 {
		t.Errorf("audit entries = %d, want 0", got)
	}
}

func testCreateCheckRefuses(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	r := newRule(nsAcme, "deploy", workload(t, h, nsAcme))

	refuse := &refusingCheck{p: r.PrincipalID, read: nil}

	err := h.Store.Create(
		t.Context(),
		r,
		trustrule.Write{Fence: fence, Entry: auditEntry(nsAcme, "create", r.ID), Check: refuse.check},
	)
	if !errors.Is(err, errIssueRefused) {
		t.Fatalf("create with a refusing issue check = %v, want its error", err)
	}

	if refuse.read != nil {
		t.Fatalf("read of the principal in the check = %v, want the transaction reads", refuse.read)
	}

	mustBeGone(t, h, nsAcme, r.ID)

	if got := auditCount(t, h, nsAcme); got != 0 {
		t.Errorf("audit entries = %d, want 0", got)
	}
}

func testUpdateNilCheck(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	r := newRule(nsAcme, "deploy", workload(t, h, nsAcme))
	mustCreate(t, h, r)

	_, err := h.Store.Update(
		t.Context(),
		nsAcme,
		changed(r),
		trustrule.Write{Fence: fence, Entry: updateEntry(nsAcme, r.ID), Check: nil},
	)
	if !errors.Is(err, trustrule.ErrInvalid) {
		t.Fatalf("update with no issue check = %v, want ErrInvalid", err)
	}

	sameRule(t, mustGet(t, h, r.ID), r)

	if got := auditCount(t, h, nsAcme); got != 1 {
		t.Errorf("audit entries = %d, want 1: the create only", got)
	}
}

func testUpdateCheckRefuses(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, nsAcme)
	r := newRule(nsAcme, "deploy", workload(t, h, nsAcme))
	mustCreate(t, h, r)

	next := changed(r)
	next.PrincipalID = workload(t, h, nsAcme)

	refuse := &refusingCheck{p: next.PrincipalID, read: nil}

	_, err := h.Store.Update(
		t.Context(),
		nsAcme,
		next,
		trustrule.Write{Fence: fence, Entry: updateEntry(nsAcme, r.ID), Check: refuse.check},
	)
	if !errors.Is(err, errIssueRefused) {
		t.Fatalf("update with a refusing issue check = %v, want its error", err)
	}

	if refuse.read != nil {
		t.Fatalf("read of the principal in the check = %v, want the transaction reads", refuse.read)
	}

	sameRule(t, mustGet(t, h, r.ID), r)

	if got := auditCount(t, h, nsAcme); got != 1 {
		t.Errorf("audit entries = %d, want 1: the create only", got)
	}
}
