package gate_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// basisEnv is a gate service with one unit whose collection and labels a test
// can change.
type basisEnv struct {
	swEnv

	units swUnits
	web   string
}

func newBasisEnv(t *testing.T) basisEnv {
	t.Helper()

	web := swUnit(t, "web").String()
	units := swUnits{
		collections: map[string]collection.Name{web: ""}, labels: map[string][]string{web: {"env:dev"}},
	}

	return basisEnv{swEnv: newSWEnv(t, units, nil), units: units, web: web}
}

// allowed makes the write of subject at the create and returns the text of
// its basis.
func (e basisEnv) allowed(t *testing.T, subject string) string {
	t.Helper()

	d, err := e.svc.GuardStateWrite(t.Context(), swWrite(t, subject, "web", gate.OperationApply))
	if err != nil {
		t.Fatalf("GuardStateWrite() = %v, want allow", err)
	}

	if d.Basis == "" || d.Revision == "" {
		t.Fatalf("decision = %+v, want a basis and a revision", d)
	}

	return d.Basis
}

// TestGuardStateStartRunsTheGatesOnlyAfterAChange checks each input of the
// decision: with no change the start writes no second record, and each change
// makes the gates run again.
func TestGuardStateStartRunsTheGatesOnlyAfterAChange(t *testing.T) {
	t.Parallel()

	for _, tt := range startCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.check(t)
		})
	}
}

// noteGate returns the gate that each case of startCases saves first.
func noteGate(message string) swGate {
	return newSWGate(atUnit, "note", "", gate.OutcomeWarn, message)
}

// startCase is one change between the create and the start of a write.
type startCase struct {
	name    string
	starter string
	change  func(t *testing.T, e basisEnv)
	stored  func(basis string) string
	again   bool
}

func startCases() []startCase {
	return []startCase{
		{name: "nothing changed", starter: "alice", change: nil, stored: nil, again: false},
		{name: "another person", starter: "bo", change: nil, stored: nil, again: true},
		{
			name: "a new gate", starter: "alice", stored: nil, again: true,
			change: func(t *testing.T, e basisEnv) {
				t.Helper()
				e.putGate(t, newSWGate(atUnit, "second", "", gate.OutcomeWarn, "Two."))
			},
		},
		{
			name: "the same ID and version with another content", starter: "alice", stored: nil, again: true,
			change: func(t *testing.T, e basisEnv) {
				t.Helper()

				ref := gate.ObjectRef{Scope: scopeAt(t, atUnit), ID: "note", Version: 1}
				if err := e.store.Gates().Delete(t.Context(), ref, e.fence, swEntry()); err != nil {
					t.Fatalf("delete the gate: %v", err)
				}

				e.putGate(t, noteGate("Other."))
			},
		},
		{
			name: "another collection", starter: "alice", stored: nil, again: true,
			change: func(t *testing.T, e basisEnv) { t.Helper(); e.units.collections[e.web] = "live" },
		},
		{
			name: "another label", starter: "alice", stored: nil, again: true,
			change: func(t *testing.T, e basisEnv) { t.Helper(); e.units.labels[e.web] = []string{"env:live"} },
		},
		{
			name: "no stored basis", starter: "alice", change: nil, again: true,
			stored: func(string) string { return "" },
		},
		{
			name: "a short stored basis", starter: "alice", change: nil, again: true,
			stored: func(basis string) string { return basis[:32] },
		},
	}
}

// check makes the write at the create, applies the change and starts the write.
func (tc startCase) check(t *testing.T) {
	t.Helper()

	e := newBasisEnv(t)
	e.putGate(t, noteGate("One."))

	stored := e.allowed(t, "alice")
	if tc.stored != nil {
		stored = tc.stored(stored)
	}

	if tc.change != nil {
		tc.change(t, e)
	}

	d, err := e.svc.GuardStateStart(t.Context(), swWrite(t, tc.starter, "web", gate.OperationApply), stored)
	if err != nil {
		t.Fatalf("GuardStateStart() = %v, want no refusal", err)
	}

	if again := d.Record != ""; again != tc.again || (len(e.records(t)) == 2) != tc.again {
		t.Fatalf("GuardStateStart() = %+v with %d records, want a second evaluation: %t",
			d, len(e.records(t)), tc.again)
	}

	if d.Revision == "" {
		t.Fatal("the decision has no revision for the store")
	}
}

// TestGuardStateStartRefuses checks the refusals of a start: a deny gate that
// someone saved after the create, and an access limit.
func TestGuardStateStartRefuses(t *testing.T) {
	t.Parallel()

	t.Run("a deny gate after the create", func(t *testing.T) {
		t.Parallel()

		e := newBasisEnv(t)
		stored := e.allowed(t, "alice")
		e.putGate(t, newSWGate(atUnit, "freeze", "", gate.OutcomeDeny, "Frozen."))

		_, err := e.svc.GuardStateStart(t.Context(), swWrite(t, "alice", "web", gate.OperationApply), stored)

		refusal, ok := errors.AsType[*gate.RefusalError](err)
		if !ok || !errors.Is(err, gate.ErrDenied) || refusal.Record == "" {
			t.Fatalf("GuardStateStart() = %v, want a deny refusal with a record", err)
		}
	})

	t.Run("nothing changed and the authentication is too old for a limit", func(t *testing.T) {
		t.Parallel()

		e := newBasisEnv(t)
		e.putLimit(t, swUnitScope(t, "web"), "recent", recentOnly)
		stored := e.allowed(t, "alice")

		w := swWrite(t, "alice", "web", gate.OperationApply)
		if d, err := e.svc.GuardStateStart(t.Context(), w, stored); err != nil || d.Record != "" {
			t.Fatalf("GuardStateStart() = %+v, %v, want allow with no evaluation", d, err)
		}

		w.Principal.TokenID = oldSignIn
		if _, err := e.svc.GuardStateStart(t.Context(), w, stored); !errors.Is(err, gate.ErrLimited) {
			t.Fatalf("GuardStateStart() = %v, want gate.ErrLimited", err)
		}
	})

	t.Run("a job token has the basis of today and still meets the gates", func(t *testing.T) {
		t.Parallel()

		e := newBasisEnv(t)
		stored := e.allowed(t, "runner-apply")

		d, err := e.svc.GuardStateStart(t.Context(), swWrite(t, "runner-apply", "web", gate.OperationApply), stored)
		if err != nil || d.Record == "" {
			t.Fatalf("GuardStateStart() = %+v, %v, want an evaluation with a record", d, err)
		}
	})

	t.Run("a job token of a plan phase", func(t *testing.T) {
		t.Parallel()

		e := newBasisEnv(t)

		_, err := e.svc.GuardStateStart(
			t.Context(), swWrite(t, "runner-plan", "web", gate.OperationApply), e.allowed(t, "alice"),
		)
		if !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("GuardStateStart() = %v, want identity.ErrDenied", err)
		}
	})
}

// TestGuardRefusesAJobWithAnotherCredential gives a job ID to a principal with
// an access token, and a job token to a principal whose subject has an access
// token. The check of a write and the check of a start refuse both, also when
// nothing changed since the decision.
func TestGuardRefusesAJobWithAnotherCredential(t *testing.T) {
	t.Parallel()

	for name, principal := range map[string]struct {
		credential identity.Credential
		jobID      string
	}{
		"a job ID with an access token":         {credential: identity.CredentialAccessToken, jobID: "42"},
		"a job token with another subject kind": {credential: identity.CredentialJobToken, jobID: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newBasisEnv(t)
			stored := e.allowed(t, "alice")
			before := len(e.records(t))

			w := swWrite(t, "alice", "web", gate.OperationApply)
			w.Principal.Credential, w.Principal.JobID = principal.credential, principal.jobID

			if _, err := e.svc.GuardStateStart(t.Context(), w, stored); !errors.Is(err, identity.ErrDenied) {
				t.Errorf("GuardStateStart() = %v, want identity.ErrDenied", err)
			}

			if _, err := e.svc.GuardStateWrite(t.Context(), w); !errors.Is(err, identity.ErrDenied) {
				t.Errorf("GuardStateWrite() = %v, want identity.ErrDenied", err)
			}

			if got := len(e.records(t)); got != before {
				t.Errorf("records = %d, want no new one after %d", got, before)
			}
		})
	}
}

// TestGuardStateStartEvaluatesAnotherOperation proves that the operation kind
// at the start is an input of the digest: a different kind evaluates again.
func TestGuardStateStartEvaluatesAnotherOperation(t *testing.T) {
	t.Parallel()

	e := newBasisEnv(t)
	e.putGate(t, noteGate("One."))
	stored := e.allowed(t, "alice")

	d, err := e.svc.GuardStateStart(
		t.Context(), swWrite(t, "alice", "web", gate.OperationDestroy), stored,
	)
	if err != nil || d.Record == "" || len(e.records(t)) != 2 {
		t.Fatalf("GuardStateStart() = %+v, %v with %d records, want a second evaluation",
			d, err, len(e.records(t)))
	}
}

// TestGuardCarriesTheStableSubjectID proves that the guard gives the stable
// ID of the principal record with its decision and with a wrapped refusal,
// and that a principal with no record has no stable ID.
func TestGuardCarriesTheStableSubjectID(t *testing.T) {
	t.Parallel()

	e := newBasisEnv(t)
	e.putGate(t, newSWGate(atUnit, "note", "", gate.OutcomeWarn, "One."))

	d, err := e.svc.GuardStateWrite(t.Context(), swWrite(t, "recorded", "web", gate.OperationApply))
	if err != nil || d.SubjectID() != "prn-recorded" {
		t.Fatalf("GuardStateWrite() = %+v, %v, want SubjectID prn-recorded", d, err)
	}

	plain, err := e.svc.GuardStateWrite(t.Context(), swWrite(t, "alice", "web", gate.OperationApply))
	if err != nil || plain.SubjectID() != "" {
		t.Fatalf("GuardStateWrite() = %+v, %v, want no SubjectID for a principal with no record", plain, err)
	}

	e.putGate(t, newSWGate(atUnit, "freeze", "", gate.OutcomeDeny, "Frozen."))
	_, err = e.svc.GuardStateWrite(t.Context(), swWrite(t, "recorded", "web", gate.OperationApply))

	var withID interface{ SubjectID() string }
	if !errors.Is(err, gate.ErrDenied) || !errors.As(err, &withID) || withID.SubjectID() != "prn-recorded" {
		t.Fatalf("GuardStateWrite() = %v, want a denial that carries SubjectID prn-recorded", err)
	}
}
