package runnerapi_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	dlauncher "opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// checkOperationPodDeniedAudit releases a claim with the reason
// operation-pod-refused and each code, and checks the one entry with the
// outcome denied, the reason, the refusal code and the release.
func checkOperationPodDeniedAudit(t *testing.T, codes ...dlauncher.PodRefusalCode) {
	t.Helper()

	for _, code := range codes {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			checkOneOperationPodRefusal(t, code)
		})
	}
}

// checkOneOperationPodRefusal releases one claim with code and checks its
// entry.
func checkOneOperationPodRefusal(t *testing.T, code dlauncher.PodRefusalCode) {
	t.Helper()

	re := newRefusalEnv(t)

	req := protocol.ReleaseRequest{
		Reason: protocol.ReleaseReasonOperationPodRefused, ExitCode: nil,
		Refusal: string(code),
	}
	if status, body := re.release(req); status != http.StatusNoContent {
		t.Fatalf("release = %d %s, want 204", status, body)
	}

	entries := claimRefusedEntries(re.aud.testAudit)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}

	checkRefusalEntry(t, re, &entries[0], protocol.ReleaseReasonOperationPodRefused, "")

	if got, _ := refusalChange(&entries[0], "refusal"); got != string(code) {
		t.Fatalf("change refusal = %q, want %q", got, code)
	}

	if got := re.rc.releaseReasons(); len(got) != 1 || got[0] != job.ReleaseOperationPodRefused {
		t.Fatalf("release reasons = %v, want [%s]", got, job.ReleaseOperationPodRefused)
	}

	if entries[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("outcome = %s, want denied", entries[0].Outcome)
	}
}

// TestOperationRestrictedDeniedAudit proves the entry of a pod that is not
// Restricted: root, privilege, capabilities.
func TestOperationRestrictedDeniedAudit(t *testing.T) {
	t.Parallel()
	checkOperationPodDeniedAudit(t, dlauncher.RefusedPrivileged, dlauncher.RefusedCapability, dlauncher.RefusedSameUser)
}

// TestOperationTemplateDeniedAudit proves the entry of a template with a shared
// or host namespace, a hostPath volume, a volume or a field that the design
// does not name, or an image with no digest.
func TestOperationTemplateDeniedAudit(t *testing.T) {
	t.Parallel()
	checkOperationPodDeniedAudit(t, dlauncher.RefusedSharedNamespace, dlauncher.RefusedHostPath,
		dlauncher.RefusedVolume, dlauncher.RefusedField, dlauncher.RefusedImage)
}

// TestOperationFilesDeniedAudit proves the entry of a refused workspace reuse.
func TestOperationFilesDeniedAudit(t *testing.T) {
	t.Parallel()
	checkOperationPodDeniedAudit(t, dlauncher.RefusedWorkspaceReuse)
}

// TestOperationPrivateDeniedAudit proves the entry of a private volume in the
// workload.
func TestOperationPrivateDeniedAudit(t *testing.T) {
	t.Parallel()
	checkOperationPodDeniedAudit(t, dlauncher.RefusedPrivateVolume, dlauncher.RefusedSecretsVolume)
}

// TestOperationLimitsDeniedAudit proves the entry of an admitted pod that
// differs from the pod that the coordinator built.
func TestOperationLimitsDeniedAudit(t *testing.T) {
	t.Parallel()
	checkOperationPodDeniedAudit(t, dlauncher.RefusedAdmittedMismatch)
}

// TestOperationPreviewIdentityDeniedAudit proves the entry of an untrusted
// TestOperationAddedPartsDeniedAudit checks the audit entry of each refusal
// of the check of the admitted pod for parts that the cluster added: the
// strict pod check refuses with the code volume, and an added part that
// changes a designed part is refused with the code admitted-mismatch.
func TestOperationAddedPartsDeniedAudit(t *testing.T) {
	t.Parallel()
	checkOperationPodDeniedAudit(t, dlauncher.RefusedVolume, dlauncher.RefusedAdmittedMismatch)
}

// preview with an identity that is not allowed.
func TestOperationPreviewIdentityDeniedAudit(t *testing.T) {
	t.Parallel()
	checkOperationPodDeniedAudit(t, dlauncher.RefusedPreviewIdentity)
}

// TestOperationPodRefusalCodesAreAllTested proves that each refusal code has a
// denied-audit test above, so a new code cannot ship with no test.
func TestOperationPodRefusalCodesAreAllTested(t *testing.T) {
	t.Parallel()

	tested := map[dlauncher.PodRefusalCode]bool{}
	for _, c := range []dlauncher.PodRefusalCode{
		dlauncher.RefusedPrivileged, dlauncher.RefusedCapability, dlauncher.RefusedSameUser,
		dlauncher.RefusedSharedNamespace, dlauncher.RefusedHostPath, dlauncher.RefusedVolume, dlauncher.RefusedField,
		dlauncher.RefusedImage, dlauncher.RefusedWorkspaceReuse, dlauncher.RefusedPrivateVolume,
		dlauncher.RefusedSecretsVolume, dlauncher.RefusedAdmittedMismatch, dlauncher.RefusedPreviewIdentity,
	} {
		tested[c] = true
	}

	for _, c := range dlauncher.PodRefusalCodes() {
		if !tested[c] {
			t.Errorf("the refusal code %q has no denied-audit test", c)
		}
	}
}

// TestOperationPodRefusalHostileRequests proves that the server refuses a
// refusal code that is not known, a code with another reason, and a code with
// an exit code: 400, no release, no entry.
func TestOperationPodRefusalHostileRequests(t *testing.T) {
	t.Parallel()

	const reason = protocol.ReleaseReasonOperationPodRefused

	tests := []struct {
		name string
		req  protocol.ReleaseRequest
	}{
		{"no code", protocol.ReleaseRequest{Reason: reason, ExitCode: nil, Refusal: ""}},
		{"unknown code", protocol.ReleaseRequest{Reason: reason, ExitCode: nil, Refusal: "not-a-code"}},
		{"code with CR LF", protocol.ReleaseRequest{Reason: reason, ExitCode: nil, Refusal: "volume\r\nx"}},
		{"code in upper case", protocol.ReleaseRequest{Reason: reason, ExitCode: nil, Refusal: "VOLUME"}},
		{"code with an exit code", protocol.ReleaseRequest{Reason: reason, ExitCode: new(67), Refusal: "volume"}},
		{"code with step-user-refused", protocol.ReleaseRequest{
			Reason: protocol.ReleaseReasonStepUserRefused, ExitCode: nil, Refusal: "volume",
		}},
		{"code with launcher-exit", protocol.ReleaseRequest{
			Reason: protocol.ReleaseReasonLauncherExit, ExitCode: new(67), Refusal: "volume",
		}},
		{"code with a plain reason", protocol.ReleaseRequest{Reason: "rescheduled", ExitCode: nil, Refusal: "volume"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			re := newRefusalEnv(t)

			if status, body := re.release(tc.req); status != http.StatusBadRequest {
				t.Fatalf("release = %d %s, want 400", status, body)
			}

			if n := len(claimRefusedEntries(re.aud.testAudit)); n != 0 {
				t.Fatalf("entries = %d, want 0", n)
			}

			if n := re.rc.released.Load(); n != 0 {
				t.Fatalf("the claimer released %d phases, want 0", n)
			}
		})
	}
}

// TestOperationSecretsVolumeDeniedAudit proves the entry of a helper that ended
// with exit code 67 because the secrets volume is not in memory: the
// coordinator releases the claim with the reason launcher-exit, and the server
// writes one denied entry with the exit code.
func TestOperationSecretsVolumeDeniedAudit(t *testing.T) {
	t.Parallel()

	re := newRefusalEnv(t)

	req := protocol.ReleaseRequest{
		Reason: protocol.ReleaseReasonLauncherExit, ExitCode: new(int(dlauncher.ExitSandbox)),
		Refusal: "",
	}
	if status, body := re.release(req); status != http.StatusNoContent {
		t.Fatalf("release = %d %s, want 204", status, body)
	}

	entries := claimRefusedEntries(re.aud.testAudit)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}

	checkRefusalEntry(t, re, &entries[0], protocol.ReleaseReasonLauncherExit, "67")
}
