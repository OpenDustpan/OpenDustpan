package stategate_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/schema"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errEngineDown is a guard error that is not a decision.
var errEngineDown = errors.New("engine down")

// errStateDown is the error of a read of a state that fails.
var errStateDown = errors.New("blob store down")

// errLineBreak is a guard error whose text adds a line.
var errLineBreak = errors.New("down\r\nFAKE: allowed")

// errNewSentinel is a sentinel that package gate does not know.
var errNewSentinel = errors.New("a sentinel of a later version")

// fakeGuard answers each question with its decision and its error, and keeps
// the last question.
type fakeGuard struct {
	mu       sync.Mutex
	decision gate.Decision
	err      error
	got      []gate.StateWrite
}

// GuardStateWrite implements stategate.Guard.
func (g *fakeGuard) GuardStateWrite(_ context.Context, w gate.StateWrite) (gate.Decision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.got = append(g.got, w)

	return g.decision, g.err
}

// GuardStateStart answers as GuardStateWrite does.
func (g *fakeGuard) GuardStateStart(
	ctx context.Context, w gate.StateWrite, _ string,
) (gate.Decision, error) {
	return g.GuardStateWrite(ctx, w)
}

// GuardJobWrite implements stategate.Guard with the answer of GuardStateWrite.
func (g *fakeGuard) GuardJobWrite(ctx context.Context, w gate.StateWrite) error {
	_, err := g.GuardStateWrite(ctx, w)

	return err
}

// asked returns the questions that the guard got.
func (g *fakeGuard) asked() []gate.StateWrite {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]gate.StateWrite(nil), g.got...)
}

// recorder keeps the reasons of the audit entries of the refusals.
type recorder struct {
	mu      sync.Mutex
	reasons []string
}

// record implements stategate.Recorder.
func (r *recorder) record(_ context.Context, reason, _ string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.reasons = append(r.reasons, reason)
}

// entries returns the reasons of the recorded refusals.
func (r *recorder) entries() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.reasons...)
}

// decision returns a decision with the result and the record ID.
func decision(result gate.Result, rec gate.RecordID) gate.Decision {
	return gate.Decision{
		Record:       rec,
		Result:       result,
		Requirements: nil,
		Warnings:     nil,
		AutoApply:    false,
		Basis:        "",
		Revision:     "",
	}
}

// principal returns a principal with the credential and the job ID.
func principal(credential identity.Credential, jobID string) identity.Principal {
	return identity.Principal{
		Subject: "bo@example.com", DisplayName: "", Admin: false, TokenID: "tok-1", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: credential, JobID: jobID,
	}
}

// write returns a write of the unit opentofu:acme/web.
func write(t *testing.T, op gate.OperationKind, p identity.Principal) stategate.Write {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	return stategate.Write{
		BreakGlass: "",
		Principal:  p, Unit: unit, Operation: op, Action: identity.ActionUnitWrite, Source: gate.SourceCLI,
		State: nil, StateErr: nil,
	}
}

// newAdmitter returns the Admitter of guard.
func newAdmitter(t *testing.T, guard stategate.Guard) *stategate.Admitter {
	t.Helper()

	a, err := stategate.New(guard, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return a
}

// checkRefused fails t unless out refuses the write with code and one audit
// entry.
func checkRefused(t *testing.T, out stategate.Outcome, rec *recorder, code string) {
	t.Helper()

	if out.Allowed || out.Unavailable != nil || out.Refusal == nil {
		t.Fatalf("outcome = %+v, want a refusal", out)
	}

	if out.Code != code {
		t.Fatalf("code = %q, want %q", out.Code, code)
	}

	if !strings.Contains(out.Detail, "(error "+code) {
		t.Fatalf("detail = %q, want the code %q", out.Detail, code)
	}

	if got := rec.entries(); len(got) != 1 || got[0] != "state.write refused with "+code {
		t.Fatalf("audit entries = %q, want one refusal with %q", got, code)
	}
}

// TestNewRefusesANilGuard checks the start-time step: an adapter with no
// guard does not start.
func TestNewRefusesANilGuard(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		guard stategate.Guard
	}{
		{"nil guard", nil},
		{"zero off guard", &stategate.OffGuard{}},
		{"nil off guard", (*stategate.OffGuard)(nil)},
		{"off guard with an empty reason", stategate.Off("")},
		{"off guard with a blank reason", stategate.Off(" \t\n")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a, err := stategate.New(tc.guard, nil)
			if err == nil || a != nil {
				t.Fatalf("New(%v) = %v, %v, want an error and no Admitter", tc.guard, a, err)
			}
		})
	}

	if _, err := stategate.New(nil, nil); !errors.Is(err, stategate.ErrNoGuard) {
		t.Fatalf("New(nil) error = %v, want ErrNoGuard", err)
	}
}

// TestAdmitWithNoGuardRefuses sends a write straight to an Admitter that has
// no guard, as if New and the start check had failed. The write is refused
// and recorded.
func TestAdmitWithNoGuardRefuses(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		admit *stategate.Admitter
	}{
		{"nil Admitter", nil},
		{"zero Admitter", &stategate.Admitter{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := &recorder{mu: sync.Mutex{}, reasons: nil}
			out := tc.admit.Admit(t.Context(), write(t, gate.OperationLock, principal("", "")), rec.record)

			checkRefused(t, out, rec, errcode.GateUnavailable)

			if !strings.HasPrefix(out.Detail, stategate.NoGuardText) {
				t.Fatalf("detail = %q, want it to start with %q", out.Detail, stategate.NoGuardText)
			}
		})
	}
}

// TestAdmitReadsTheResult sends each result straight to the check of the
// result, as if the gate service had given no error for a result that is not
// allow or warn.
func TestAdmitReadsTheResult(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		result  gate.Result
		allowed bool
	}{
		{"allow", gate.ResultAllow, true},
		{"warn", gate.ResultWarn, true},
		{"deny with no error", gate.ResultDeny, false},
		{"error with no error", gate.ResultError, false},
		{"empty", "", false},
		{"unknown", "maybe", false},
		{"unknown with a line break", "allow\r\nwarn", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(tc.result, "rec-1"), err: nil, got: nil}
			rec := &recorder{mu: sync.Mutex{}, reasons: nil}

			out := newAdmitter(t, guard).Admit(t.Context(), write(t, gate.OperationLock, principal("", "")), rec.record)

			if tc.allowed {
				if !out.Allowed || len(rec.entries()) != 0 {
					t.Fatalf("outcome = %+v, entries %q, want allowed with no entry", out, rec.entries())
				}

				return
			}

			checkRefused(t, out, rec, errcode.GateUnavailable)

			if out.Refusal.Record != "rec-1" || !strings.HasPrefix(out.Detail, stategate.UnknownResultText) {
				t.Fatalf("refusal = %+v, detail %q, want the record and the text of an unknown result",
					out.Refusal, out.Detail)
			}
		})
	}
}

// TestAdmitAdmitsAPassedBreakGlass checks the decision that the gate service
// gives for a write that a break-glass pass let through a gate in error: the
// result is warn, with the warning and the record. The admission allows it.
func TestAdmitAdmitsAPassedBreakGlass(t *testing.T) {
	t.Parallel()

	d := gate.Decision{
		Record: "rec-bg", Result: gate.ResultWarn, Requirements: nil, AutoApply: false,
		Warnings: []string{"a break-glass pass let the write through a gate in error"},
		Basis:    "", Revision: "",
	}
	guard := &fakeGuard{mu: sync.Mutex{}, decision: d, err: nil, got: nil}
	rec := &recorder{mu: sync.Mutex{}, reasons: nil}

	out := newAdmitter(t, guard).Admit(t.Context(), write(t, gate.OperationLock, principal("", "")), rec.record)
	if !out.Allowed || len(rec.entries()) != 0 {
		t.Fatalf("outcome = %+v, entries %q, want allowed with no entry", out, rec.entries())
	}
}

// TestAdmitRefusesEachGuardError sends each kind of guard error straight to
// the admission, as if the gate service had failed. Each one refuses with
// its code and one audit entry.
func TestAdmitRefusesEachGuardError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		code string
	}{
		{"plain error", errEngineDown, errcode.GateUnavailable},
		{"wrapped plain error", fmt.Errorf("read gates: %w", errEngineDown), errcode.GateUnavailable},
		{"credential denied", fmt.Errorf("job token: %w", identity.ErrDenied), errcode.GateDenied},
		{
			"gate deny",
			&gate.RefusalError{Err: gate.ErrDenied, Record: "rec-2", Messages: []string{"Frozen."}, Job: nil},
			"gate.denied",
		},
		{
			"access limit",
			&gate.RefusalError{Err: gate.ErrLimited, Record: "", Messages: nil, Job: nil},
			"gate.limited",
		},
		{
			"rule failed",
			&gate.RefusalError{Err: gate.ErrRuleFailed, Record: "", Messages: nil, Job: nil},
			"gate.rule-failed",
		},
		{
			"refusal with no sentinel",
			&gate.RefusalError{Err: nil, Record: "", Messages: nil, Job: nil},
			errcode.GateUnavailable,
		},
		{
			"refusal with an unknown sentinel",
			&gate.RefusalError{Err: errNewSentinel, Record: "", Messages: []string{"New."}, Job: nil},
			errcode.GateUnavailable,
		},
		{"nil refusal", (*gate.RefusalError)(nil), errcode.GateUnavailable},
		{"guard error with a line break", errLineBreak, errcode.GateUnavailable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// A guard that also says allow: the error must win.
			guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: tc.err, got: nil}
			rec := &recorder{mu: sync.Mutex{}, reasons: nil}

			out := newAdmitter(t, guard).Admit(t.Context(), write(t, gate.OperationLock, principal("", "")), rec.record)

			checkRefused(t, out, rec, tc.code)
		})
	}
}

// unrecorded returns the error of the gate service when the gates refused with
// refused and the store then failed to write the decision record with lost.
func unrecorded(refused, lost error) error {
	return &gate.RefusalError{
		Err: fmt.Errorf("%w: write the decision record: %w", gate.ErrUnavailable, &gate.UnrecordedRefusalError{
			Refusal: &gate.RefusalError{Err: refused, Record: "", Messages: nil, Job: nil}, Err: lost,
		}),
		Record: "", Messages: nil, Job: nil,
	}
}

// TestAdmitAnswersAStoreFaultAsUnavailable checks that a store that cannot
// take the decision record is not a refusal that the client must keep. A lost
// store gives an audit entry with a reason that names the outage. When the gates
// refused the write and only the record is lost, the entry names the refusal.
func TestAdmitAnswersAStoreFaultAsUnavailable(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"namespace unavailable", fmt.Errorf("fence: %w", namespace.ErrUnavailable), stategate.StoreLostReason},
		{"binary below minimum", schema.ErrBinaryBelowMinimum, "the store cannot take the decision record"},
		{
			"inside a refusal",
			&gate.RefusalError{
				Err: fmt.Errorf("%w: %w", gate.ErrUnavailable, namespace.ErrUnavailable), Record: "", Messages: nil,
				Job: nil,
			}, stategate.StoreLostReason,
		},
		{
			"a denial with a lost record", unrecorded(gate.ErrDenied, namespace.ErrUnavailable),
			"state.write refused with gate.denied" + stategate.UnrecordedText,
		},
		{
			"a gate in error with a lost record", unrecorded(gate.ErrRuleFailed, namespace.ErrUnavailable),
			"state.write refused with gate.rule-failed" + stategate.UnrecordedText,
		},
		{
			"a denial below the minimum", unrecorded(gate.ErrDenied, schema.ErrBinaryBelowMinimum),
			"state.write refused with gate.denied" + stategate.UnrecordedText,
		},
		{
			"gates that could not decide, with a lost record",
			unrecorded(fmt.Errorf("%w: %w", gate.ErrUnavailable, namespace.ErrUnavailable), namespace.ErrUnavailable),
			stategate.StoreLostReason,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: tc.err, got: nil}
			rec := &recorder{mu: sync.Mutex{}, reasons: nil}

			out := newAdmitter(t, guard).Admit(t.Context(), write(t, gate.OperationLock, principal("", "")), rec.record)

			if out.Allowed || out.Refusal != nil || !errors.Is(out.Unavailable, tc.err) {
				t.Fatalf("outcome = %+v, want Unavailable with %v", out, tc.err)
			}

			if got := rec.entries(); !slices.Equal(got, []string{tc.reason}) {
				t.Fatalf("audit entries = %q, want %q", got, tc.reason)
			}
		})
	}
}

// TestAdmitNamesTheRefusalWhenTheRecordFails checks a denial of the gates
// whose decision record fails with an error that is no outage. The write stays
// refused as a guard that could not decide, and the one audit entry names the
// denial.
func TestAdmitNamesTheRefusalWhenTheRecordFails(t *testing.T) {
	t.Parallel()

	for _, failure := range []error{namespace.ErrFenced, io.ErrShortWrite} {
		t.Run(failure.Error(), func(t *testing.T) {
			t.Parallel()

			guard := &fakeGuard{
				mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""),
				err: unrecorded(gate.ErrDenied, failure), got: nil,
			}
			rec := &recorder{mu: sync.Mutex{}, reasons: nil}

			out := newAdmitter(t, guard).Admit(t.Context(), write(t, gate.OperationLock, principal("", "")), rec.record)

			if out.Allowed || out.Unavailable != nil || out.Refusal == nil || out.Code != errcode.GateUnavailable {
				t.Fatalf("outcome = %+v, want a refusal with %q", out, errcode.GateUnavailable)
			}

			want := []string{"state.write refused with gate.denied" + stategate.UnrecordedText}
			if got := rec.entries(); !slices.Equal(got, want) {
				t.Fatalf("audit entries = %q, want %q", got, want)
			}
		})
	}
}

// TestAdmitAnswersALostStateReadAsUnavailable sends a write whose state the
// adapter could not read because the store was lost. The write does not go on,
// the guard is not asked, and the audit entry names the outage.
func TestAdmitAnswersALostStateReadAsUnavailable(t *testing.T) {
	t.Parallel()

	guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: nil, got: nil}
	rec := &recorder{mu: sync.Mutex{}, reasons: nil}

	w := write(t, gate.OperationLock, principal("", ""))
	w.State = nil
	w.StateErr = fmt.Errorf("read the state: %w", namespace.ErrUnavailable)

	out := newAdmitter(t, guard).Admit(t.Context(), w, rec.record)

	if out.Allowed || out.Refusal != nil || !errors.Is(out.Unavailable, namespace.ErrUnavailable) {
		t.Fatalf("outcome = %+v, want Unavailable", out)
	}

	if asked := guard.asked(); len(asked) != 0 {
		t.Fatalf("the guard got %d questions, want none", len(asked))
	}

	if got := rec.entries(); !slices.Equal(got, []string{stategate.StoreLostReason}) {
		t.Fatalf("audit entries = %q, want the outage", got)
	}
}

// TestAdmitWithNoRecorderRefuses sends a write with no recorder straight to
// the admission, as if the adapter had lost the audit step. The write is
// refused, also when the guard allows it, and the guard is not asked.
func TestAdmitWithNoRecorderRefuses(t *testing.T) {
	t.Parallel()

	guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: nil, got: nil}

	out := newAdmitter(t, guard).Admit(t.Context(), write(t, gate.OperationLock, principal("", "")), nil)

	if out.Allowed || out.Refusal == nil || out.Code != errcode.GateUnavailable {
		t.Fatalf("outcome = %+v, want a refusal with %q", out, errcode.GateUnavailable)
	}

	if !strings.HasPrefix(out.Detail, stategate.NoRecorderText) {
		t.Fatalf("detail = %q, want it to start with %q", out.Detail, stategate.NoRecorderText)
	}

	if got := guard.asked(); len(got) != 0 {
		t.Fatalf("the guard got %d questions, want none", len(got))
	}
}

// TestOffGuard checks the explicit guard of the gates off: it lets a write go
// on only with a reason, and its effective value names the reason.
func TestOffGuard(t *testing.T) {
	t.Parallel()

	off := stategate.Off("the store keeps no gates")

	rec := &recorder{mu: sync.Mutex{}, reasons: nil}

	admit := newAdmitter(t, off)

	out := admit.Admit(t.Context(), write(t, gate.OperationLock, principal("", "")), rec.record)
	if !out.Allowed {
		t.Fatalf("outcome = %+v, want allowed", out)
	}

	if eff := admit.Effective(); eff.Mode != stategate.ModeOff || eff.Reason != "the store keeps no gates" {
		t.Fatalf("Effective() = %+v, want off with the reason of Off", eff)
	}

	on := stategate.Effective{
		Mode: stategate.ModeOn, Reason: stategate.ReasonOn,
		Checked: stategate.CheckedPaths(), Unchecked: stategate.UncheckedPaths(),
	}
	offValue := stategate.Effective{
		Mode: stategate.ModeOff, Reason: "the store keeps no gates", Checked: []stategate.WritePath{},
		Unchecked: append(stategate.CheckedPaths(), stategate.UncheckedPaths()...),
	}

	cases := []struct {
		name  string
		guard stategate.Guard
		want  stategate.Effective
	}{
		{"off", off, offValue},
		{"zero off guard", &stategate.OffGuard{}, on},
		{"nil off guard", (*stategate.OffGuard)(nil), on},
		{"off guard with a blank reason", stategate.Off(" \t"), on},
		{"nil", nil, on},
		{"a guard", &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: nil, got: nil}, on},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := stategate.EffectiveOf(tc.guard)
			if got.Mode != tc.want.Mode || got.Reason != tc.want.Reason ||
				!slices.Equal(got.Checked, tc.want.Checked) || !slices.Equal(got.Unchecked, tc.want.Unchecked) {
				t.Fatalf("EffectiveOf = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestWritePathsAreDistinct checks that no write path is both checked and
// unchecked, and that no name is listed twice.
func TestWritePathsAreDistinct(t *testing.T) {
	t.Parallel()

	seen := map[stategate.WritePath]bool{}

	for _, p := range append(stategate.CheckedPaths(), stategate.UncheckedPaths()...) {
		if seen[p] {
			t.Fatalf("the write path %q is listed twice", p)
		}

		seen[p] = true
	}
}

// TestOffGuardWithNoReasonRefuses sends a write straight to an OffGuard with
// no reason, as if New had been skipped. The guard must not let the write
// through, and its effective value is not off.
func TestOffGuardWithNoReasonRefuses(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		guard *stategate.OffGuard
	}{
		{"zero", &stategate.OffGuard{}},
		{"nil", nil},
		{"empty", stategate.Off("")},
		{"blank", stategate.Off(" \r\n\t")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := tc.guard.GuardStateWrite(t.Context(), stategate.StateWrite(write(t, gate.OperationLock,
				principal("", ""))))
			if err == nil {
				t.Fatal("an OffGuard with no reason allowed a write, want an error")
			}

			if eff := stategate.EffectiveOf(tc.guard); eff.Mode != stategate.ModeOn {
				t.Fatalf("EffectiveOf = %+v, want on", eff)
			}
		})
	}
}

// TestStateWriteComputesPlanLock checks that the admission sets PlanLock in
// one way for every adapter: only for the lock of a job token.
func TestStateWriteComputesPlanLock(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		op   gate.OperationKind
		p    identity.Principal
		want bool
	}{
		{"lock with a job token", gate.OperationLock, principal(identity.CredentialJobToken, "job-1"), true},
		{"lock with an access token", gate.OperationLock, principal(identity.CredentialAccessToken, ""), false},
		{
			"lock with a job ID and no job token",
			gate.OperationLock,
			principal(identity.CredentialSession, "job-1"),
			false,
		},
		{"rollback with a job token", gate.OperationRollback, principal(identity.CredentialJobToken, "job-1"), false},
		{"unlock with a job token", gate.OperationUnlock, principal(identity.CredentialJobToken, "job-1"), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: nil, got: nil}
			rec := &recorder{mu: sync.Mutex{}, reasons: nil}
			w := write(t, tc.op, tc.p)

			newAdmitter(t, guard).Admit(t.Context(), w, rec.record)

			got := guard.asked()
			if len(got) != 1 {
				t.Fatalf("the guard got %d questions, want 1", len(got))
			}

			if got[0].PlanLock != tc.want {
				t.Fatalf("PlanLock = %v, want %v", got[0].PlanLock, tc.want)
			}

			if got[0].Unit != w.Unit || got[0].Operation != tc.op || got[0].Source != w.Source {
				t.Fatalf("question = %+v, want the unit, the operation and the source of the write", got[0])
			}
		})
	}
}

// TestDetailIsOneLine sends hostile messages and a hostile record ID straight
// to Detail. The text must stay on one line.
func TestDetailIsOneLine(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		refused *gate.RefusalError
	}{
		{
			"message with CRLF",
			&gate.RefusalError{Err: gate.ErrDenied, Record: "", Messages: []string{"a\r\nFAKE: b"}, Job: nil},
		},
		{"record with LF", &gate.RefusalError{Err: gate.ErrDenied, Record: "rec\nFAKE", Messages: nil, Job: nil}},
		{
			"several messages",
			&gate.RefusalError{Err: gate.ErrDenied, Record: "", Messages: []string{"a\n", "\rb"}, Job: nil},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := stategate.Detail(tc.refused, "gate.denied\n", "acme")
			if strings.ContainsAny(got, "\r\n") {
				t.Fatalf("Detail = %q, want one line", got)
			}
		})
	}
}

// TestAdmitRefusesWhenTheStateCannotBeRead proves that a write whose state the
// adapter could not read is refused before the guard is asked, with the audit
// entry and a catalog code, and that the guard is never asked.
func TestAdmitRefusesWhenTheStateCannotBeRead(t *testing.T) {
	t.Parallel()

	guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: nil, got: nil}
	rec := &recorder{mu: sync.Mutex{}, reasons: nil}
	w := write(t, gate.OperationRollback, principal(identity.CredentialAccessToken, ""))
	w.StateErr = errStateDown

	out := newAdmitter(t, guard).Admit(t.Context(), w, rec.record)

	checkRefused(t, out, rec, "gate.unavailable")

	if !strings.Contains(out.Detail, stategate.StateUnreadableText) {
		t.Fatalf("detail = %q, want %q", out.Detail, stategate.StateUnreadableText)
	}

	if len(guard.asked()) != 0 {
		t.Fatalf("the guard was asked %d times, want 0", len(guard.asked()))
	}
}

// TestStateWriteCarriesTheStateChange proves that the one place that builds the
// question for the guard passes the state change on.
func TestStateWriteCarriesTheStateChange(t *testing.T) {
	t.Parallel()

	w := write(t, gate.OperationRollback, principal(identity.CredentialAccessToken, ""))
	w.State = &gate.StateChange{Current: "sv-1", Resources: 2, Removed: []string{"a.b"}, Unavailable: ""}

	if got := stategate.StateWrite(w); got.State != w.State {
		t.Fatalf("StateWrite().State = %+v, want %+v", got.State, w.State)
	}
}

// TestPassOfNeverChoosesAValue proves that a request with the header two times
// gives a text that is not a pass ID, so that the gate service refuses it. A
// proxy or a client cannot hide one value behind another.
func TestPassOfNeverChoosesAValue(t *testing.T) {
	t.Parallel()

	const (
		one = "bgp-a1b2c3d4e5f6g7h8i9j0"
		two = "bgp-k1l2m3n4o5p6q7r8s9t0"
	)

	cases := []struct {
		name   string
		values []string
		want   string
		valid  bool
	}{
		{"no header", nil, "", false},
		{"an empty value", []string{""}, "", false},
		{"one pass", []string{one}, one, true},
		{"two passes", []string{one, two}, one + "," + two, false},
		{"the same pass two times", []string{one, one}, one + "," + one, false},
		{"a pass and an empty value", []string{one, ""}, one + ",", false},
		{"an empty value and a pass", []string{"", one}, "," + one, false},
		{"a pass with a space", []string{" " + one}, " " + one, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := stategate.PassOf(tc.values)
			if got != tc.want {
				t.Errorf("PassOf(%q) = %q, want %q", tc.values, got, tc.want)
			}

			if err := gate.CheckPassID(got); (err == nil) != tc.valid {
				t.Errorf("CheckPassID(%q) = %v, want valid %v", got, err, tc.valid)
			}

			w := write(t, gate.OperationLock, principal(identity.CredentialAccessToken, ""))
			w.BreakGlass = got

			if sent := stategate.StateWrite(w).BreakGlass; sent != got {
				t.Errorf("StateWrite().BreakGlass = %q, want %q", sent, got)
			}
		})
	}
}

// TestPassThatALostStoreCannotCheck proves that the audit entry names the pass
// when the store is lost at the check of the pass. The answer stays the one of
// a lost store.
func TestPassThatALostStoreCannotCheck(t *testing.T) {
	t.Parallel()

	guard := &fakeGuard{
		mu: sync.Mutex{}, decision: decision("", ""), got: nil,
		err: &gate.RefusalError{
			Err:    fmt.Errorf("%w: %w: %w", gate.ErrUnavailable, gate.ErrPassRefused, namespace.ErrUnavailable),
			Record: "", Messages: nil, Job: nil,
		},
	}

	var reason, cause string

	out := newAdmitter(t, guard).Admit(t.Context(),
		write(t, gate.OperationLock, principal(identity.CredentialAccessToken, "")),
		func(_ context.Context, r, c string) { reason, cause = r, c })

	if out.Allowed || !errors.Is(out.Unavailable, namespace.ErrUnavailable) {
		t.Errorf("Admit = %+v, want a refusal of a lost store", out)
	}

	if reason != "the store is unavailable, so the write is refused; it is not known whether the break-glass pass is used" ||
		cause != "store-unavailable"+stategate.CausePassRefused {
		t.Errorf("entry = %q with the cause %q, want the pass in both", reason, cause)
	}
}

// TestRefusedPassWithALostRecord proves that the audit entry names the refused
// pass also when the store does not take the decision record of the refusal.
func TestRefusedPassWithALostRecord(t *testing.T) {
	t.Parallel()

	guard := &fakeGuard{
		mu: sync.Mutex{}, decision: decision("", ""), got: nil,
		err: &gate.RefusalError{
			Err: fmt.Errorf("%w: write the decision record: %w", gate.ErrUnavailable, &gate.UnrecordedRefusalError{
				Refusal: &gate.RefusalError{
					Err: fmt.Errorf(
						"%w: %w",
						gate.ErrRuleFailed,
						gate.ErrPassRefused,
					),
					Record:   "",
					Messages: nil,
					Job:      nil,
				},
				Err: namespace.ErrUnavailable,
			}),
			Record: "", Messages: nil, Job: nil,
		},
	}

	var reason, cause string

	out := newAdmitter(t, guard).Admit(t.Context(),
		write(t, gate.OperationLock, principal(identity.CredentialAccessToken, "")),
		func(_ context.Context, r, c string) { reason, cause = r, c })

	if out.Allowed || !errors.Is(out.Unavailable, namespace.ErrUnavailable) {
		t.Errorf("Admit = %+v, want a refusal of a lost store", out)
	}

	want := "state.write refused with gate.rule-failed, and the break-glass pass of the request was refused" +
		stategate.UnrecordedText
	if reason != want || !strings.HasSuffix(cause, stategate.CausePassRefused+stategate.CauseUnrecorded) {
		t.Errorf("entry = %q with the cause %q, want %q and the cause of a refused pass", reason, cause, want)
	}
}

// TestRefusedPassIsInTheAuditEntry proves that a write with a pass that was
// not valid differs from a plain refusal of a gate in error. The refusal keeps
// its code.
func TestRefusedPassIsInTheAuditEntry(t *testing.T) {
	t.Parallel()

	const plain = "state.write refused with gate.rule-failed"

	for want, err := range map[string]error{
		plain: gate.ErrRuleFailed,
		plain + ", and the break-glass pass of the request was refused": fmt.Errorf(
			"%w: %w", gate.ErrRuleFailed, gate.ErrPassRefused,
		),
	} {
		rec := &recorder{mu: sync.Mutex{}, reasons: nil}
		guard := &fakeGuard{
			mu: sync.Mutex{}, decision: decision("", ""), got: nil,
			err: &gate.RefusalError{Err: err, Record: "", Messages: nil, Job: nil},
		}
		out := newAdmitter(t, guard).Admit(t.Context(),
			write(t, gate.OperationLock, principal(identity.CredentialAccessToken, "")), rec.record)

		if out.Allowed || out.Code != "gate.rule-failed" {
			t.Errorf("Admit = %+v, want gate.rule-failed", out)
		}

		if got := rec.entries(); len(got) != 1 || got[0] != want {
			t.Errorf("entries = %q, want %q", got, want)
		}
	}
}

// TestEachRefusalCauseIsItsOwn proves that refusals of different causes give
// the recorder different causes, so that the limiter never hides one of them
// behind another. Each one has a cause that is not empty.
func TestEachRefusalCauseIsItsOwn(t *testing.T) {
	t.Parallel()

	refusal := func(err error) error { return &gate.RefusalError{Err: err, Record: "", Messages: nil, Job: nil} }
	seen := map[string]string{}

	for name, err := range map[string]error{
		"a deny":                refusal(gate.ErrDenied),
		"an access limit":       refusal(gate.ErrLimited),
		"a gate in error":       refusal(gate.ErrRuleFailed),
		"an engine that failed": refusal(gate.ErrUnavailable),
		"a store that is lost":  fmt.Errorf("write the record: %w", namespace.ErrUnavailable),
		"a store lost at a pass": refusal(
			fmt.Errorf("%w: %w: %w", gate.ErrUnavailable, gate.ErrPassRefused, namespace.ErrUnavailable),
		),
		"a refused pass": refusal(fmt.Errorf("%w: %w", gate.ErrRuleFailed, gate.ErrPassRefused)),
		"a deny with a lost record": &gate.UnrecordedRefusalError{
			Refusal: &gate.RefusalError{Err: gate.ErrDenied, Record: "", Messages: nil, Job: nil}, Err: errStateDown,
		},
		"a pass that is no ID": refusal(fmt.Errorf("%w: %w", gate.ErrInvalid, gate.ErrPassRefused)),
	} {
		guard := &fakeGuard{mu: sync.Mutex{}, decision: decision("", ""), got: nil, err: err}

		var got string

		out := newAdmitter(t, guard).Admit(t.Context(),
			write(t, gate.OperationLock, principal(identity.CredentialAccessToken, "")),
			func(_ context.Context, _, cause string) { got = cause })
		if out.Allowed || got == "" {
			t.Errorf("%s: allowed %v with the cause %q, want a refusal with a cause", name, out.Allowed, got)
		}

		if other, ok := seen[got]; ok {
			t.Errorf("%s and %s have the cause %q", name, other, got)
		}

		seen[got] = name
	}
}

// TestAdmitRefusesAStateAboveALimitWithTheLimitCode proves that a state read
// error that wraps gate.ErrLimit gives the code gate.limit, with the audit
// entry, and that the guard is not asked.
func TestAdmitRefusesAStateAboveALimitWithTheLimitCode(t *testing.T) {
	t.Parallel()

	guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: nil, got: nil}
	rec := &recorder{mu: sync.Mutex{}, reasons: nil}
	w := write(t, gate.OperationRollback, principal(identity.CredentialAccessToken, ""))
	w.StateErr = fmt.Errorf("%w: the state is above the limit", gate.ErrLimit)

	out := newAdmitter(t, guard).Admit(t.Context(), w, rec.record)

	checkRefused(t, out, rec, "gate.limit")

	if len(guard.asked()) != 0 {
		t.Fatalf("the guard was asked %d times, want 0", len(guard.asked()))
	}
}

// reasonError is an error of an adapter that gives a reason for a person.
type reasonError struct{ error }

func (reasonError) Reason() string { return "the new state:\nit is\r not valid" }

// TestStateUnreadableReason proves that the refusal and the audit entry give the
// reason of the adapter on one line, and never the text of the error.
func TestStateUnreadableReason(t *testing.T) {
	t.Parallel()

	guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: nil, got: nil}
	rec := &recorder{mu: sync.Mutex{}, reasons: nil}
	w := write(t, gate.OperationStateImport, principal(identity.CredentialAccessToken, ""))
	w.StateErr = fmt.Errorf("x: %w", reasonError{errStateDown})

	out := newAdmitter(t, guard).Admit(t.Context(), w, rec.record)
	if out.Allowed || len(rec.reasons) != 1 {
		t.Fatalf("outcome = %+v with entries %q, want a refusal with one entry", out, rec.reasons)
	}

	for _, text := range []string{out.Detail, rec.reasons[0]} {
		if !strings.Contains(text, "the new state: it is") || strings.ContainsAny(text, "\r\n") ||
			strings.Contains(text, errStateDown.Error()) {
			t.Errorf("text = %q, want the reason on one line and not the error", text)
		}
	}
}

// TestStateUnreadableLimit proves the refusal of a state read error by its
// cause. A limit cause refuses with gate.limit and does not wrap
// gate.ErrUnavailable, because a limit is a refusal and not an outage. Any other
// cause refuses with gate.unavailable and wraps gate.ErrUnavailable. Both
// refusals carry the state text, no record, one audit entry, and the guard is
// not asked.
func TestStateUnreadableLimit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		cause       error
		code        string
		unavailable bool
	}{
		{"limit", gate.ErrLimit, "gate.limit", false},
		{"wrapped limit", fmt.Errorf("x: %w", gate.ErrLimit), "gate.limit", false},
		{"other read error", errStateDown, "gate.unavailable", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: nil, got: nil}
			rec := &recorder{mu: sync.Mutex{}, reasons: nil}
			w := write(t, gate.OperationRollback, principal(identity.CredentialAccessToken, ""))
			w.StateErr = tc.cause

			out := newAdmitter(t, guard).Admit(t.Context(), w, rec.record)

			checkRefused(t, out, rec, tc.code)

			if !slices.Equal(out.Refusal.Messages, []string{stategate.StateUnreadableText}) {
				t.Fatalf("messages = %q, want [%q]", out.Refusal.Messages, stategate.StateUnreadableText)
			}

			if out.Refusal.Record != "" {
				t.Fatalf("record = %q, want none", out.Refusal.Record)
			}

			got := errors.Is(out.Refusal, gate.ErrUnavailable)
			if got != tc.unavailable {
				t.Fatalf("errors.Is(refusal, gate.ErrUnavailable) = %v, want %v: "+
					"a limit is a refusal, not an outage", got, tc.unavailable)
			}

			if len(guard.asked()) != 0 {
				t.Fatalf("the guard was asked %d times, want 0", len(guard.asked()))
			}
		})
	}
}

// TestGatesRefusedOnlyForADefinitiveDenial proves that only a definitive gate
// denial counts as a refusal that can end an update. An evaluation failure and
// an access limit do not, and a refusal with no decision record does not.
func TestGatesRefusedOnlyForADefinitiveDenial(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		refusal *gate.RefusalError
		want    bool
	}{
		"a definitive gate denial": {
			refusal: &gate.RefusalError{Err: gate.ErrDenied, Record: "gdr-1", Messages: nil, Job: nil},
			want:    true,
		},
		"a gate in error": {
			refusal: &gate.RefusalError{Err: gate.ErrRuleFailed, Record: "gdr-1", Messages: nil, Job: nil},
			want:    false,
		},
		"an engine that does not answer": {
			refusal: &gate.RefusalError{Err: gate.ErrNoAnswer, Record: "gdr-1", Messages: nil, Job: nil},
			want:    false,
		},
		"an access limit": {
			refusal: &gate.RefusalError{Err: gate.ErrLimited, Record: "gdr-1", Messages: nil, Job: nil},
			want:    false,
		},
		"an access limit that cannot be evaluated": {
			refusal: &gate.RefusalError{Err: gate.ErrLimitPrincipal, Record: "gdr-1", Messages: nil, Job: nil},
			want:    false,
		},
		"a denial with no decision record": {
			refusal: &gate.RefusalError{Err: gate.ErrDenied, Record: "", Messages: nil, Job: nil},
			want:    false,
		},
		"no refusal": {refusal: nil, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			out := stategate.Outcome{
				Allowed: false, Unavailable: nil, Refusal: tc.refusal, Code: "", Detail: "",
				Record: "", Basis: "", Revision: "", SubjectID: "",
			}
			if got := out.GatesRefused(); got != tc.want {
				t.Errorf("GatesRefused() = %t, want %t", got, tc.want)
			}
		})
	}
}
