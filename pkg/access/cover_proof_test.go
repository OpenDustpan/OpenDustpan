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

// compareApproved orders held actions by action and then by object.
func compareApproved(a, b access.HeldAction) int {
	if c := strings.Compare(string(a.Action), string(b.Action)); c != 0 {
		return c
	}

	return strings.Compare(a.Object.String(), b.Object.String())
}

// TestCoverProof tests newCoverProof in one table: a holder that covers the
// target gets a proof with the sorted actions of the target, a holder that
// lacks an action gets no proof and that action, an empty target gets a proof
// with an empty set, and a compare that fails gets no proof and an error.
func TestCoverProof(t *testing.T) {
	t.Parallel()

	r := newCoverReaches(t)

	settings := &switchSettings{inner: access.FixedSettings(true), fail: atomic.Bool{}}
	cfg := r.fixture.reach()
	cfg.Settings = settings

	broken, err := access.ReachOf(t.Context(), cfg, r.holdID)
	if err != nil {
		t.Fatalf("reach: %v", err)
	}

	type proofCase struct {
		name         string
		holder       access.Reach
		target       access.Reach
		failSettings bool
		wantProof    bool
		wantMissing  bool
		wantApproved bool
		wantErr      bool
	}

	cases := []proofCase{
		{
			name: "covering holder", holder: r.holder, target: r.plain, failSettings: false,
			wantProof: true, wantMissing: false, wantApproved: true, wantErr: false,
		},
		{
			name: "holder lacks an action", holder: r.holder, target: r.ops, failSettings: false,
			wantProof: false, wantMissing: true, wantApproved: false, wantErr: false,
		},
		{
			name: "empty target", holder: r.holder, target: access.Reach{}, failSettings: false,
			wantProof: true, wantMissing: false, wantApproved: false, wantErr: false,
		},
		{
			name: "compare fails", holder: broken, target: r.plain, failSettings: true,
			wantProof: false, wantMissing: false, wantApproved: false, wantErr: true,
		},
	}

	// The cases run in order: the last case turns the settings read off.
	for _, tc := range cases {
		settings.fail.Store(tc.failSettings)

		res, proofErr := access.NewCoverProofForTest(t.Context(), tc.holder, tc.target)

		gotShape := proofShape{
			proof: res.HasProof, missing: len(res.Missing) != 0, approved: len(res.Approved) != 0, err: proofErr != nil,
		}
		wantShape := proofShape{
			proof: tc.wantProof, missing: tc.wantMissing, approved: tc.wantApproved, err: tc.wantErr,
		}

		if gotShape != wantShape {
			t.Errorf("%s: got %+v, want %+v (err = %v)", tc.name, gotShape, wantShape, proofErr)
		}

		if !slices.IsSortedFunc(res.Approved, compareApproved) {
			t.Errorf("%s: approved reach is not sorted: %v", tc.name, res.Approved)
		}
	}
}

// proofShape is what a case of TestCoverProof checks about a result.
type proofShape struct {
	proof, missing, approved, err bool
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

// TestCoverProofOnlyFromCompare is the hostile test of the cover proof: the
// check refuses the zero value of the proof and accepts a proof that comes
// from the compare, and a holder that covers all but one action of the target
// never gets a proof. In the second case the holder is svc-plain, which has
// the viewer role only, and the target is svc-ops, which has one more action.
func TestCoverProofOnlyFromCompare(t *testing.T) {
	t.Parallel()

	r := newCoverReaches(t)

	t.Run("nil proof is no proof", func(t *testing.T) {
		t.Parallel()

		if err := access.RequireNoCoverProofForTest(); !errors.Is(err, access.ErrEscalation) {
			t.Fatalf("err = %v, want ErrEscalation", err)
		}

		if err := access.RequireCoverProofFromCompareForTest(access.Reach{}); err != nil {
			t.Fatalf("a proof from the compare: err = %v, want nil", err)
		}
	})

	t.Run("the last step of the check refuses a missing proof", func(t *testing.T) {
		t.Parallel()

		err := access.RefuseReachNoProofForTest(t.Context(), "principal-1")
		if !errors.Is(err, access.ErrEscalation) || !errors.Is(err, access.ErrNoCoverProofForTest) {
			t.Fatalf("err = %v, want ErrEscalation caused by the missing proof", err)
		}

		want := access.ErrEscalation.Error() +
			": the reach of an object that you cannot read is not inside the reach of the caller"
		if err.Error() != want {
			t.Fatalf("text = %q, want %q", err.Error(), want)
		}

		if err := access.RefuseReachWithProofForTest(t.Context(), "principal-1", access.Reach{}); err != nil {
			t.Fatalf("a compare with a proof: err = %v, want nil", err)
		}
	})

	t.Run("all but one action", func(t *testing.T) {
		t.Parallel()

		res, err := access.NewCoverProofForTest(t.Context(), r.plain, r.ops)
		if err != nil || res.HasProof || len(res.Missing) == 0 {
			t.Fatalf("proof = %+v, err = %v, want no proof and the missing actions", res, err)
		}
	})
}
