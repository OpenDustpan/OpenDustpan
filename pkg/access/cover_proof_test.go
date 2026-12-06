package access_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/setting"
)

// TestCoverProof tests newCoverProof: a holder that covers the target gets a
// proof with the sorted actions of the target, a holder that lacks an action
// gets no proof and that action, and a compare that fails gets no proof.
func TestCoverProof(t *testing.T) {
	t.Parallel()

	f, acct := coverFixture(t)

	acctRec, err := f.store.GetPrincipalBySubject(t.Context(), acct.Subject)
	if err != nil {
		t.Fatalf("admin principal: %v", err)
	}

	holder, err := access.ReachOf(t.Context(), f.reach(), acctRec.ID)
	if err != nil {
		t.Fatalf("holder reach: %v", err)
	}

	plain, err := access.ReachOf(t.Context(), f.reach(), "prn-svc-plain")
	if err != nil {
		t.Fatalf("plain reach: %v", err)
	}

	ops, err := access.ReachOf(t.Context(), f.reach(), "prn-svc-ops")
	if err != nil {
		t.Fatalf("ops reach: %v", err)
	}

	t.Run("covering holder", func(t *testing.T) {
		t.Parallel()

		res, proofErr := access.NewCoverProofForTest(t.Context(), holder, plain)
		if proofErr != nil || !res.HasProof || len(res.Missing) != 0 {
			t.Fatalf("proof = %+v, err = %v, want a proof and no missing action", res, proofErr)
		}

		if len(res.Approved) == 0 {
			t.Fatal("approved reach is empty, want the actions of the target")
		}

		if !slices.IsSortedFunc(res.Approved, func(a, b access.HeldAction) int {
			if c := compareStrings(a.Object.String(), b.Object.String()); c != 0 {
				return c
			}

			return compareStrings(string(a.Action), string(b.Action))
		}) {
			t.Fatalf("approved reach is not sorted: %v", res.Approved)
		}
	})

	t.Run("holder lacks an action", func(t *testing.T) {
		t.Parallel()

		res, proofErr := access.NewCoverProofForTest(t.Context(), holder, ops)
		if proofErr != nil || res.HasProof || len(res.Missing) == 0 {
			t.Fatalf("proof = %+v, err = %v, want no proof and a missing action", res, proofErr)
		}
	})

	t.Run("empty target", func(t *testing.T) {
		t.Parallel()

		res, proofErr := access.NewCoverProofForTest(t.Context(), holder, access.Reach{})
		if proofErr != nil || !res.HasProof || len(res.Approved) != 0 || len(res.Missing) != 0 {
			t.Fatalf("proof = %+v, err = %v, want a proof with an empty set", res, proofErr)
		}
	})

	t.Run("compare fails", func(t *testing.T) {
		t.Parallel()

		settings := &switchSettings{inner: access.FixedSettings(true)}
		cfg := f.reach()
		cfg.Settings = settings

		broken, brokenErr := access.ReachOf(t.Context(), cfg, acctRec.ID)
		if brokenErr != nil {
			t.Fatalf("reach: %v", brokenErr)
		}

		settings.fail.Store(true)

		res, proofErr := access.NewCoverProofForTest(t.Context(), broken, plain)
		if proofErr == nil || res.HasProof {
			t.Fatalf("proof = %+v, err = %v, want no proof and an error", res, proofErr)
		}
	})
}

// switchSettings is a settings port whose reads fail after fail is set.
type switchSettings struct {
	inner access.Settings
	fail  atomic.Bool
}

// Effective answers as the inner port, or fails when fail is set.
func (s *switchSettings) Effective(ctx context.Context, scope setting.Scope, key string) (setting.Item, error) {
	if s.fail.Load() {
		return setting.Item{}, errSettingsDown
	}

	return s.inner.Effective(ctx, scope, key) //nolint:wrapcheck // test double
}

var errSettingsDown = errors.New("settings down")

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// TestCoverProofOnlyFromCompare is the hostile test of the cover proof: the
// check refuses the zero value of the proof, and a holder that covers all
// but one action never gets a proof.
func TestCoverProofOnlyFromCompare(t *testing.T) {
	t.Parallel()

	f, _ := coverFixture(t)

	t.Run("zero value is no proof", func(t *testing.T) {
		t.Parallel()

		if err := access.RequireCoverProofForTest(false, access.Reach{}); !errors.Is(err, access.ErrEscalation) {
			t.Fatalf("err = %v, want ErrEscalation", err)
		}

		if err := access.RequireCoverProofForTest(true, access.Reach{}); err != nil {
			t.Fatalf("a proof from the compare: err = %v, want nil", err)
		}
	})

	t.Run("all but one action", func(t *testing.T) {
		t.Parallel()

		// The holder is svc-plain, which has the viewer role only; the
		// target is svc-ops, which has one more action.
		holder, err := access.ReachOf(t.Context(), f.reach(), "prn-svc-plain")
		if err != nil {
			t.Fatalf("holder reach: %v", err)
		}

		target, err := access.ReachOf(t.Context(), f.reach(), "prn-svc-ops")
		if err != nil {
			t.Fatalf("target reach: %v", err)
		}

		res, err := access.NewCoverProofForTest(t.Context(), holder, target)
		if err != nil || res.HasProof || len(res.Missing) == 0 {
			t.Fatalf("proof = %+v, err = %v, want no proof and the missing actions", res, err)
		}
	})
}
