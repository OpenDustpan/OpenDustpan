package access_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/setting"
)

// coverReaches holds the reaches that the tests of the cover proof compare:
// an administrator, a service principal with the viewer role only, and a
// service principal with one more action.
type coverReaches struct {
	fixture *fixture
	holder  access.Reach
	plain   access.Reach
	ops     access.Reach
	holdID  string
}

// newCoverReaches seeds the cover fixture and reads the three reaches.
func newCoverReaches(t *testing.T) coverReaches {
	t.Helper()

	f, acct := coverFixture(t)

	acctRec, err := f.store.GetPrincipalBySubject(t.Context(), acct.Subject)
	if err != nil {
		t.Fatalf("admin principal: %v", err)
	}

	read := func(id string) access.Reach {
		r, readErr := access.ReachOf(t.Context(), f.reach(), id)
		if readErr != nil {
			t.Fatalf("reach of %q: %v", id, readErr)
		}

		return r
	}

	return coverReaches{
		fixture: f,
		holder:  read(acctRec.ID),
		plain:   read("prn-svc-plain"),
		ops:     read("prn-svc-ops"),
		holdID:  acctRec.ID,
	}
}

// compareHeld orders held actions by object and then by action.
func compareHeld(a, b access.HeldAction) int {
	if c := strings.Compare(a.Object.String(), b.Object.String()); c != 0 {
		return c
	}

	return strings.Compare(string(a.Action), string(b.Action))
}

// TestCoverProofCoveringHolder tests that a holder that covers the target
// gets a proof with the sorted actions of the target.
func TestCoverProofCoveringHolder(t *testing.T) {
	t.Parallel()

	r := newCoverReaches(t)

	res, err := access.NewCoverProofForTest(t.Context(), r.holder, r.plain)
	if err != nil || !res.HasProof || len(res.Missing) != 0 {
		t.Fatalf("proof = %+v, err = %v, want a proof and no missing action", res, err)
	}

	if len(res.Approved) == 0 {
		t.Fatal("approved reach is empty, want the actions of the target")
	}

	if !slices.IsSortedFunc(res.Approved, compareHeld) {
		t.Fatalf("approved reach is not sorted: %v", res.Approved)
	}
}

// TestCoverProofHolderLacksAction tests that a holder that lacks an action
// gets no proof and the missing action.
func TestCoverProofHolderLacksAction(t *testing.T) {
	t.Parallel()

	r := newCoverReaches(t)

	res, err := access.NewCoverProofForTest(t.Context(), r.holder, r.ops)
	if err != nil || res.HasProof || len(res.Missing) == 0 {
		t.Fatalf("proof = %+v, err = %v, want no proof and a missing action", res, err)
	}
}

// TestCoverProofEmptyTarget tests that an empty target gets a proof with an
// empty set.
func TestCoverProofEmptyTarget(t *testing.T) {
	t.Parallel()

	r := newCoverReaches(t)

	res, err := access.NewCoverProofForTest(t.Context(), r.holder, access.Reach{})
	if err != nil || !res.HasProof || len(res.Approved) != 0 || len(res.Missing) != 0 {
		t.Fatalf("proof = %+v, err = %v, want a proof with an empty set", res, err)
	}
}

// TestCoverProofCompareFails tests that a compare that fails gives no proof
// and an error.
func TestCoverProofCompareFails(t *testing.T) {
	t.Parallel()

	r := newCoverReaches(t)

	settings := &switchSettings{inner: access.FixedSettings(true), fail: atomic.Bool{}}
	cfg := r.fixture.reach()
	cfg.Settings = settings

	broken, err := access.ReachOf(t.Context(), cfg, r.holdID)
	if err != nil {
		t.Fatalf("reach: %v", err)
	}

	settings.fail.Store(true)

	res, err := access.NewCoverProofForTest(t.Context(), broken, r.plain)
	if err == nil || res.HasProof {
		t.Fatalf("proof = %+v, err = %v, want no proof and an error", res, err)
	}
}

// switchSettings is a settings port whose reads fail after fail is set.
type switchSettings struct {
	inner access.Settings
	fail  atomic.Bool
}

var errSettingsDown = errors.New("settings down")

// Effective answers as the inner port, or fails when fail is set.
func (s *switchSettings) Effective(ctx context.Context, scope setting.Scope, key string) (setting.Item, error) {
	if s.fail.Load() {
		return setting.Item{}, errSettingsDown
	}

	return s.inner.Effective(ctx, scope, key)
}

// TestCoverProofZeroValueIsNoProof is the hostile test of the check of the
// proof: the check refuses the zero value of the proof, and accepts a proof
// that comes from the compare.
func TestCoverProofZeroValueIsNoProof(t *testing.T) {
	t.Parallel()

	if err := access.RequireNoCoverProofForTest(); !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("err = %v, want ErrEscalation", err)
	}

	if err := access.RequireCoverProofFromCompareForTest(access.Reach{}); err != nil {
		t.Fatalf("a proof from the compare: err = %v, want nil", err)
	}
}

// TestCoverProofAllButOneAction is the hostile test of the compare: a holder
// that covers all but one action of the target never gets a proof. The
// holder is svc-plain, which has the viewer role only. The target is
// svc-ops, which has one more action.
func TestCoverProofAllButOneAction(t *testing.T) {
	t.Parallel()

	r := newCoverReaches(t)

	res, err := access.NewCoverProofForTest(t.Context(), r.plain, r.ops)
	if err != nil || res.HasProof || len(res.Missing) == 0 {
		t.Fatalf("proof = %+v, err = %v, want no proof and the missing actions", res, err)
	}
}
