package headertest

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
)

// Kept says what the replay record of an operation with an Idempotency-Key
// keeps after the request.
type Kept string

const (
	// KeptAnswer is a record that keeps what the replay answers again. The
	// answer must hold no secret that the server shows only once or never, for
	// example a token or a signing key, because the server stores it as it is.
	KeptAnswer Kept = "answer"
	// KeptObjectID is a record that keeps only the ID of the object that the
	// request made. An operation whose answer can hold a secret needs it.
	KeptObjectID Kept = "object ID"
)

// KeptRecords returns what the replay record keeps for each operation of the
// API description that takes an Idempotency-Key. A test compares the list with
// the description, so a new operation fails until its author reads its answer
// and adds it to a list below. Before you add an operation to emptyAnswers or
// fullAnswers, make sure that its answer can hold no secret.
func KeptRecords() map[string]Kept {
	records := map[string]Kept{}

	for _, id := range slices.Concat(emptyAnswers(), fullAnswers()) {
		records[id] = KeptAnswer
	}

	for _, id := range objectIDAnswers() {
		records[id] = KeptObjectID
	}

	return records
}

// emptyAnswers returns the operations that answer 204 with no body.
func emptyAnswers() []string {
	return []string{
		"deleteAccessLimit",
		"deleteApprovalDefault",
		"deleteApprovalRule",
		"deleteAuditSigningKey",
		"deleteBootstrapToken",
		"deleteCollectionAccessLimit",
		"deleteCollectionApprovalDefault",
		"deleteCollectionApprovalRule",
		"deleteCollectionGate",
		"deleteCollectionOwnershipRule",
		"deleteCollectionPathSet",
		"deleteGate",
		"deleteGitHostApp",
		"deleteGitHostConnection",
		"deleteGitHostInstallation",
		"deleteInstallationAccessLimit",
		"deleteInstallationApprovalRule",
		"deleteInstallationGate",
		"deleteInstallationOwnershipRule",
		"deleteInstallationPathSet",
		"deleteNotificationSink",
		"deleteNotificationSinkSigningKey",
		"deleteNotificationSubscription",
		"deleteOwnToken",
		"deleteOwnershipRule",
		"deletePathSet",
		"deleteProfile",
		"deleteProfileTag",
		"deleteRunnerPool",
		"deleteUnitAccessLimit",
		"deleteUnitApprovalDefault",
		"deleteUnitApprovalRule",
		"deleteUnitGate",
		"deleteUnitOwnershipRule",
		"deleteUnitPathSet",
		"deleteView",
		"detachProfile",
		"drainRunner",
		"removeRegistryKey",
		"resetUnitSettings",
		"retireRunner",
		"revokeRunnerJoinToken",
	}
}

// fullAnswers returns the operations whose answer the record keeps with its
// body.
//
// The answers of these hold no secret that the server shows only once or
// never. They can hold free text of a user that a read shows too, for
// example a label, a reason or the value of an environment variable of a
// step. startJob and fireTrigger store no answer: the job holds the key, and
// the replay reads the job. A write of the gate configuration answers the stored
// object as the read of that object does: policy text, names and globs. A change of
// a sharing rule answers the names of outputs, also of secret ones, and never a value.
func fullAnswers() []string {
	return []string{
		"addRegistryKey",
		"attachProfile",
		"bulkLockUnits",
		"bulkReplaceUnitSettings",
		"bulkUnlockUnits",
		"closeChangeOrder",
		"createChangeOrder",
		"createGitHostConnection",
		"createNotificationSubscription",
		"createProfile",
		"createProfileRevision",
		"createRunnerPool",
		"fireTrigger",
		"installGatePack",
		"makeGitHostConnectionDefault",
		"publishModuleRelease",
		"publishPluginRelease",
		"publishProviderRelease",
		"putGitHostApp",
		"putGitHostInstallation",
		"putProfileTag",
		"reauthorizeProfileAttachment",
		"redeliverNotification",
		"releaseUnitChangeHolds",
		"replaceCollectionSharingRule",
		"replaceNamespaceSharingRule",
		"replaceNotificationSink",
		"replaceNotificationSubscription",
		"replaceCollectionUnitDefaults",
		"replaceUnitDefaults",
		"replaceUnitSettings",
		"replaceUnitSharingRule",
		"restoreProfile",
		"retractProfileRevision",
		"rollbackProfile",
		"setAccessLimit",
		"setApprovalDefault",
		"setApprovalRule",
		"setCollectionAccessLimit",
		"setCollectionApprovalDefault",
		"setCollectionApprovalRule",
		"setCollectionGate",
		"setCollectionOwnershipRule",
		"setCollectionPathSet",
		"setGate",
		"setInstallationAccessLimit",
		"setInstallationApprovalRule",
		"setInstallationGate",
		"setInstallationOwnershipRule",
		"setInstallationPathSet",
		"setOwnershipRule",
		"setPathSet",
		"setUnitAccessLimit",
		"setUnitApprovalDefault",
		"setUnitApprovalRule",
		"setUnitGate",
		"setUnitOwnershipRule",
		"setUnitPathSet",
		"startJob",
		"startJobApply",
		"storeJobUnstoredState",
		"testNotificationSink",
		"updateNamespaceIPAllowlist",
		"updateNamespaceSettings",
		"updateProfileLabels",
		"updateProfileSettings",
		"updateRunnerPool",
		"updateSettings",
	}
}

// objectIDAnswers returns the operations whose answer the record does not keep.
// The answers of these hold a signing key, a token, a passkey challenge,
// session cookies or the values of a profile,
// except createView: a view belongs to one person, and it can hold a label
// value that names something private.
func objectIDAnswers() []string {
	return []string{
		"addNotificationSinkSigningKey",
		"beginSecondFactorPasskey",
		"createNotificationSink",
		"createOwnToken",
		"createRunnerJoinToken",
		"createView",
		"issueBreakGlassPass",
		"openProfile",
		"rotateOwnToken",
		"signInWithSecondFactor",
	}
}

// CheckRecord fails when the answers to two requests with one key do not match
// what KeptRecords says for the operation id. Check calls it. A test of an
// adapter that does not use Check calls it in its own test of a replay.
func CheckRecord(t *testing.T, id string, first, again Answer) {
	t.Helper()

	if problem := recordProblem(id, first, again); problem != "" {
		t.Errorf("%s with one Idempotency-Key twice: %s", id, problem)
	}
}

// recordProblem compares the answers to two requests with one key with what
// the record of the operation must keep. It returns the empty string when they
// match. It never returns a body, because the first answer can hold a secret.
func recordProblem(id string, first, again Answer) string {
	refused := again.Status == http.StatusConflict &&
		strings.Contains(again.Body, errcode.RequestIdempotencyKeyReplayedSecret)

	switch kept := KeptRecords()[id]; kept {
	case KeptObjectID:
		if !refused {
			return fmt.Sprintf("the replay answers %d, want 409 %s: the record must keep only the object ID",
				again.Status, errcode.RequestIdempotencyKeyReplayedSecret)
		}
	case KeptAnswer:
		if refused || again.Status != first.Status {
			return fmt.Sprintf(
				"the replay answers %d, want the first answer with status %d", again.Status, first.Status,
			)
		}
	default:
		return "KeptRecords does not say what the replay record keeps: read the answer for secrets and add the operation"
	}

	return ""
}
