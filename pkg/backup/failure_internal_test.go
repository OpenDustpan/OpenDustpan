package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/secret"
)

// errDriver is an error of a driver or of a store, with text that no person
// may see.
var errDriver = errors.New(`dial tcp 10.9.8.7:5432: password "canary-secret" refused` + "\nlevel=INFO forged")

// ownerError is a failed open that names a unit, as the state opener gives it.
type ownerError struct{ err error }

func (e *ownerError) Error() string { return "private: " + e.err.Error() }

func (e *ownerError) Unwrap() error { return e.err }

func (e *ownerError) StateOwner() string {
	return `deleted workspace "prod" (ws-1) in namespace "acme"`
}

// hostileErrors returns the forms in which the text of a driver reaches the
// backup.
func hostileErrors() map[string]error {
	return map[string]error{
		"plain":       errDriver,
		"wrapped":     fmt.Errorf("canary-secret: %w", errDriver),
		"joined":      errors.Join(errDriver, errDriver),
		"a path":      &fs.PathError{Op: "open", Path: "/canary-secret", Err: errDriver},
		"an address":  &url.Error{Op: "Get", URL: "https://canary-secret@10.9.8.7/", Err: errDriver},
		"known cause": fmt.Errorf("canary-secret: %w", errors.Join(blob.ErrNotFound, errDriver)),
	}
}

// TestFailureTextHoldsNoForeignText proves that no marked step and no unknown
// error shows the text of the error that stopped it, and that the text stays on
// one line.
func TestFailureTextHoldsNoForeignText(t *testing.T) {
	t.Parallel()

	ref := BlobRef{Key: "namespaces/ns-1/tofu/ws-1/sv-1/a1\nforged", MD5: [16]byte{}, Size: 1, Sealed: true}

	steps := map[string]func(error) error{
		"unmarked": func(err error) error { return err },
		"read":     func(err error) error { return readFailure(ref, err) },
		"state":    func(err error) error { return failState(ref, err) },
		"owner":    func(err error) error { return failState(ref, &ownerError{err: err}) },
		"export":   func(err error) error { return exportFailure(nil, err) },
		"missing":  func(err error) error { return missingDamage(ref, err) },
		"damaged":  func(err error) error { return mismatchDamage(ref, ReasonChecksum, err) },
		"unopened": func(err error) error { return mismatchDamage(ref, ReasonUnopened, failState(ref, err)) },
		"registry": func(err error) error {
			return &registryFileError{
				entry: RegistryFileEntry{Release: "net\nforged", Version: "1.0.0", SHA256: "", Size: 0}, err: err,
			}
		},
	}

	for step, mark := range steps {
		for name, hostile := range hostileErrors() {
			t.Run(step+"/"+name, func(t *testing.T) {
				t.Parallel()

				requireOwnText(t, failureOf(step, fmt.Errorf("backup: %w", mark(hostile))))
			})
		}
	}
}

// requireOwnText fails when got has no text, no cause of the list or the text
// of a hostile error.
func requireOwnText(t *testing.T, got Failure) {
	t.Helper()

	if got.Text() == "" || !slices.Contains(FailureCauses(), got.Cause()) {
		t.Fatalf("failure = %+v, want a text and a cause of the list", got)
	}

	for _, foreign := range []string{"canary", "10.9.8.7", "dial tcp", "\n"} {
		if strings.Contains(got.Text(), foreign) {
			t.Errorf("text %q holds %q", got.Text(), foreign)
		}
	}
}

// refusedWriter is a table file that the target refused.
func refusedWriter() *targetWriter {
	return &targetWriter{
		pipe: nil, done: nil, size: 0, limit: 0, once: sync.Once{},
		closeErr: failAt(CauseTarget, errDriver, "the backup cannot write a table file to the target"), cancel: nil,
	}
}

// goneError is an open of a state whose row a purge removed.
type goneError struct {
	err error
}

func (e *goneError) Error() string { return e.err.Error() }

func (e *goneError) Unwrap() error { return e.err }

func (*goneError) StateGone() string { return `state version "sv-1" of the workspace "ws-1"` }

type sourceReadError struct{ error }

func (*sourceReadError) StateBlobReadFailed() {}
func (e *sourceReadError) Unwrap() error      { return e.error }

// TestFailureNamesTheStepAndTheObject proves the cause and the words of each
// kind of failure.
func TestFailureNamesTheStepAndTheObject(t *testing.T) {
	t.Parallel()

	const key = "namespaces/ns-1/tofu/ws-1/sv-1/a1"

	ref := BlobRef{Key: key, MD5: [16]byte{}, Size: 1, Sealed: true}
	owned := &ownerError{err: fmt.Errorf("open: %w", secret.ErrKeyNotFound)}

	for _, tc := range []struct {
		name  string
		err   error
		cause FailureCause
		want  []string
	}{
		{
			name: "the state of a deleted workspace", err: failState(ref, owned), cause: CauseStateUnreadable,
			want: []string{`deleted workspace "prod" (ws-1) in namespace "acme"`, key, secret.ErrKeyNotFound.Error()},
		},
		{
			name: "the blob store is unavailable", err: failState(ref, &ownerError{err: &sourceReadError{error: errDriver}}), cause: CauseBlobStore,
			want: []string{key, `deleted workspace "prod"`, "blob store"},
		},
		{
			name:  "the missing state of a deleted workspace",
			err:   missingDamage(ref, failState(ref, &ownerError{err: &sourceReadError{error: blob.ErrNotFound}})),
			cause: CauseBlobMissing, want: []string{`deleted workspace "prod"`, key, blob.ErrNotFound.Error()},
		},
		{
			name: "a missing blob", err: missingDamage(ref, errDriver), cause: CauseBlobMissing,
			want: []string{key, "does not hold it"},
		},
		{
			name: "a damaged blob", err: mismatchDamage(ref, ReasonSize, errDriver), cause: CauseBlobDamaged,
			want: []string{key, "does not match the data"},
		},
		{
			name: "a registry file",
			err: &registryFileError{
				entry: RegistryFileEntry{Release: "net", Version: "1.0.0", SHA256: "", Size: 0},
				err:   readFailure(ref, errDriver),
			},
			cause: CauseBlobStore, want: []string{`release "net" version "1.0.0"`, key},
		},
		{
			name: "the tables", err: exportFailure(nil, errDriver), cause: CauseDatabase,
			want: []string{"cannot read the tables of the database"},
		},
		{
			name:  "a table file that the target refuses",
			err:   exportFailure([]*targetWriter{refusedWriter()}, errDriver),
			cause: CauseTarget, want: []string{"table file to the target"},
		},
		{
			name: "a limit", err: refuseUnverified([]string{"a", "b"}, 1), cause: CauseRefused,
			want: []string{"more than the limit of 1"},
		},
		{
			name: "a release row with no file values in the export",
			err: exportFailure(nil, fmt.Errorf("row: %w", &RegistryFileRowError{
				Release: "net\nforged", Version: "1.0.0", SHA256: "ab12", Problem: "the row holds no size",
			})),
			cause: CauseRefused, want: []string{`release "net\nforged" version "1.0.0"`, `"ab12"`, "holds no size"},
		},
		{
			name: "a state that a purge removed", err: failState(ref, &goneError{err: secret.ErrKeyNotFound}),
			cause: CauseDataRemoved, want: []string{`workspace "ws-1"`, "while the backup ran", "start the backup again"},
		},
		{
			name: "a missing blob of a state that a purge removed",
			err:  missingDamage(ref, failState(ref, &goneError{err: blob.ErrNotFound})), cause: CauseDataRemoved,
			want: []string{`workspace "ws-1"`, "start the backup again"},
		},
		{name: "a stop", err: nil, cause: CauseStopped, want: []string{EndedWithoutFinishText}},
		{name: "an unknown error", err: errDriver, cause: CauseOther, want: []string{"write step", "server log"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := StoppedFailure()
			if tc.err != nil {
				got = failureOf(StepWrite, tc.err)
			}

			if got.Cause() != tc.cause {
				t.Errorf("cause = %q, want %q", got.Cause(), tc.cause)
			}

			for _, want := range tc.want {
				if !strings.Contains(got.Text(), want) {
					t.Errorf("text = %q, want %q in it", got.Text(), want)
				}
			}
		})
	}
}

// TestOnlyThePreBackupStopSaysNothingChanged proves that the text of a restore
// says that the live data did not change for a failed backup of the live data,
// and not for the same failure at another place.
func TestOnlyThePreBackupStopSaysNothingChanged(t *testing.T) {
	t.Parallel()

	const unchanged = "The live data did not change."

	ended := &endedFailedError{text: "the backup cannot read the tables of the database"}
	stopped := fmt.Errorf("backup live data before restore rst-1: %w", preBackupFailure(ended))

	want := ErrPreBackupFailed.Error() + ": the backup cannot read the tables of the database. " + unchanged
	if got := stableRestoreText(stopped); got != want {
		t.Errorf("text = %q, want %q", got, want)
	}

	if got := restoreErrorCode(stopped); got != CodePreBackupFailed {
		t.Errorf("code = %q, want %q", got, CodePreBackupFailed)
	}

	if !permanentRestoreError(stopped) {
		t.Error("the restore tries again after a backup that ended as failed")
	}

	for name, err := range map[string]error{
		"a failed backup at another step": fmt.Errorf("after the swap: %w", ended),
		"a wait that broke off":           preBackupFailure(errDriver),
	} {
		if got := stableRestoreText(err); strings.Contains(got, unchanged) || strings.Contains(got, "canary") {
			t.Errorf("%s: text = %q", name, got)
		}
	}
}

// unreadableTarget refuses a read with driver text that must stay out of the row.
type unreadableTarget struct{ blob.Store }

func (unreadableTarget) Get(context.Context, blob.Key) (io.ReadCloser, error) { return nil, errDriver }

func TestTargetReadFailure(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"read pointer", "check attempt", "corrupt pointer"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkTargetReadFailure(t, name)
		})
	}
}

func checkTargetReadFailure(t *testing.T, name string) {
	t.Helper()
	ctx := t.Context()
	fence := durable.StepFence{Operation: "op-step-write", Token: 42, Step: StepFinish}
	target := newStepTarget()
	svc := stepService(
		unreadableTarget{Store: target},
		newStepRegistry(),
		newStepOps(stepOperation(fence.Operation), 42),
	)
	prefix, err := newAttemptPrefix(stepID, "42")
	if err != nil {
		t.Fatal(err)
	}
	var got Failure
	svc.OnFailure(func(_ ID, end End) { got = end.Failure })
	switch name {
	case "read pointer":
		err = svc.refuseFinished(ctx, stepID)
		if err != nil {
			err = svc.failRow(ctx, fence, stepID, err)
		}
	case "check attempt":
		err = svc.checkFinishAttempt(ctx, fence, stepID, prefix)
	case "corrupt pointer":
		key, keyErr := livePointerKey(stepID)
		if keyErr != nil {
			t.Fatal(keyErr)
		}
		target.objects[key.String()] = []byte("{")
		svc.target = target
		err = svc.writeFinishPointer(ctx, svc, fence, stepID, prefix)
	default:
		t.Fatalf("unknown case %q", name)
	}
	if err == nil || got.Cause() != CauseTarget || !strings.Contains(got.Text(), "target") {
		t.Fatalf("failure = %q, want target", got.Cause())
	}
	requireOwnText(t, got)
}

func TestUnknownFailureUsesOnlyKnownSteps(t *testing.T) {
	t.Parallel()
	if !strings.Contains(failureOf(StepFinish, errDriver).Text(), "finish step") {
		t.Error("missing finish step")
	}
	requireOwnText(t, failureOf(errDriver.Error(), errDriver))
}

// TestConfirmOnlyTheSameFailure guards the read after a lost commit reply.
// A different holder's failure must not cause another count.
func TestConfirmOnlyTheSameFailure(t *testing.T) {
	t.Parallel()
	reg := newStepRegistry()
	svc := stepService(newStepTarget(), reg, newStepOps(stepOperation("op-step-write"), 42))
	end := End{EndedAt: claimTestTime(), Failure: StoppedFailure(), Attempt: ""}
	if svc.confirmFailedEnd(t.Context(), stepID, end) {
		t.Fatal("counted a running row")
	}
	row := reg.rows[stepID]
	row.State, row.Error, row.EndedAt = StateFailed, end.Failure.Text(), end.EndedAt
	reg.rows[stepID] = row
	if !svc.confirmFailedEnd(t.Context(), stepID, end) {
		t.Fatal("missed the committed end")
	}
	row.Error = "another failure"
	reg.rows[stepID] = row
	if svc.confirmFailedEnd(t.Context(), stepID, end) {
		t.Fatal("counted another failure")
	}
	row.Error, row.EndedAt = end.Failure.Text(), row.EndedAt.Add(time.Millisecond)
	reg.rows[stepID] = row
	if svc.confirmFailedEnd(t.Context(), stepID, end) {
		t.Fatal("counted the failure of another write")
	}
}
