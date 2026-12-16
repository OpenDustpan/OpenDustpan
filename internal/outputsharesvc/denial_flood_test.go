package outputsharesvc_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/outputshare"
)

func TestDenialFloodIsLimited(t *testing.T) {
	t.Parallel()
	rig := encryptedReadRig(t)
	for range 100 {
		_, err := rig.checker.CheckRead(t.Context(), personRequest(latestID, false))
		wantDenial(t, err, outputshare.CheckClientEncrypted, outputshare.ErrClientEncrypted)
	}
	if len(rig.audit.entries) != 1 {
		t.Fatalf("wrote %d denials, want one", len(rig.audit.entries))
	}
}
