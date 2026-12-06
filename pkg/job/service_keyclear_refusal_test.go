package job_test

import (
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestStartWritesOneDenialWhenTheStoreRefusesTheKeyClear proves that a start
// that the store refuses at the clear of an expired key gets exactly one denied
// audit entry with a fixed reason. The store wraps job.ErrInvalid in the
// refusal; without the denial branch of Start the refusal fails closed but
// leaves no record.
func TestStartWritesOneDenialWhenTheStoreRefusesTheKeyClear(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
	}{
		{
			name: "units in another namespace",
			err: fmt.Errorf("%w: %w: the old unit, the new unit and the start entry are not in one namespace",
				job.ErrInvalid, audit.ErrInvalidEntry),
		},
		{
			name: "a reason that does not validate",
			err: fmt.Errorf("validate the audit entry of the clear of the key: %w: %w",
				job.ErrInvalid, audit.ErrInvalidEntry),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, storeFails(tt.err))

			_, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
			if !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("Start = %v, want ErrInvalid", err)
			}

			checkRefusedStart(t, r, requestRefusedReason)
		})
	}
}
