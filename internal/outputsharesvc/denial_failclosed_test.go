package outputsharesvc_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/outputshare"
)

func TestDroppedDenialStaysRefused(t *testing.T) {
	t.Parallel()
	rig := encryptedReadRig(t)
	rec := readRecorder(t, rig)
	for _, id := range []string{"first", "second"} {
		ctx := deniedReadContext(t, rec, "192.0.2.4:80", "test", id)
		_, err := rig.checker.CheckRead(ctx, new(personRequest(latestID, false)))
		wantDenial(t, err, outputshare.CheckClientEncrypted, outputshare.ErrClientEncrypted)
	}
	checkReadEntry(t, rig, "192.0.2.4", "test", "first")
}

func TestDenialAppendFailureStaysRefused(t *testing.T) {
	t.Parallel()
	rig := encryptedReadRig(t)
	rec := readRecorder(t, rig)
	rig.audit.err = errPort
	for _, id := range []string{"failed", "retry"} {
		ctx := deniedReadContext(t, rec, "192.0.2.4:80", "test", id)
		_, err := rig.checker.CheckRead(ctx, new(personRequest(latestID, false)))
		wantDenial(t, err, outputshare.CheckClientEncrypted, outputshare.ErrClientEncrypted)
		rig.audit.err = nil
	}
	checkReadEntry(t, rig, "192.0.2.4", "test", "retry")
}
