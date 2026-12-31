//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package job

import (
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
)

// TestHoldRefusalReason checks the reason that commits with a denied claim.
// The longest stack and namespace names together can exceed the audit limit.
func TestHoldRefusalReason(t *testing.T) {
	t.Parallel()

	var (
		c  DurableClaimer
		op durable.Operation
		j  Job
	)
	c.now = time.Now

	name := strings.Repeat("a", 100)
	held := &changehold.HeldError{
		Noun: "Stack", Name: name + "/" + name, Namespace: name, Running: false,
		UnitID: "stk-" + strings.Repeat("b", 20), Job: "job-" + strings.Repeat("c", 20),
	}
	if audit.ValidateReason(held.Error()) == nil {
		t.Fatal("the test needs a reason over the audit limit")
	}

	end := c.holdRefusal(&op, &j, held)
	command := "release-hold --namespace " + name + " " + held.UnitID + " --reason TEXT"
	if audit.ValidateReason(end.reason) != nil || !strings.Contains(end.reason, held.Job) ||
		!strings.Contains(end.reason, command) {
		t.Fatalf("want a valid reason with the job and release command, got %q", end.reason)
	}
	if len(end.entries) != 1 || end.entries[0].Reason != end.reason || end.operation.Failure.Message != end.reason {
		t.Fatal("the audit, job and operation must give the same reason")
	}

	held.Name = "project/stack"
	if got := c.holdRefusal(&op, &j, held).reason; got != held.Error() {
		t.Fatalf("short reason = %q, want %q", got, held.Error())
	}

	held.Job = "bad\njob"
	if got := c.holdRefusal(&op, &j, held).reason; got != ErrChangeHold.Error() {
		t.Fatalf("unsafe reason = %q, want the fixed hold reason", got)
	}
}
