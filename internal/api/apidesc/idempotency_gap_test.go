package apidesc_test

import (
	"encoding/json"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc"
)

// keylessWrites returns the operations that write and do not take the
// Idempotency-Key header yet. Each write must take it, so this list can only
// get shorter: do not add an operation. Remove an operation when its route
// takes the header.
func keylessWrites() []string {
	return []string{
		"addBreakGlassAccount",
		"approveAuditChain",
		"approveJob",
		"beginPasskeyRegistration",
		"beginPasskeySignIn",
		"bulkLockUnits",
		"bulkUnlockUnits",
		"cancelJob",
		"cancelRestore",
		"changeOwnPassword",
		"checkGitHostConnection",
		"checkNamespaceIssuerCopy",
		"confirmGitHostAppRotation",
		"confirmJob",
		"createAgentSecret",
		"createCollection",
		"createFreeze",
		"createLocalUser",
		"createNamespaceIssuerKeys",
		"createPlacementRule",
		"createRunnerJoinToken",
		"createRunnerPool",
		"createTrustRule",
		"createUnitTrigger",
		"deleteAgentConnection",
		"deleteAgentSecret",
		"deleteCollection",
		"deleteCollectionContext",
		"deleteGitHostLink",
		"deleteNamespaceContext",
		"deleteOwnTokenIPAllowlist",
		"deletePlacementRule",
		"deletePrincipalGitHostLink",
		"deleteRunnerPool",
		"deleteTrigger",
		"deleteTrustBundleVersion",
		"deleteTrustRule",
		"deleteUnitContext",
		"deprecateRegistryRelease",
		"drainRunner",
		"endFreeze",
		"enterMaintenance",
		"exchangeWorkloadToken",
		"finishPasskeyRegistration",
		"finishPasskeySignIn",
		"forceUnlockCollection",
		"forceUnlockNamespace",
		"leaveMaintenance",
		"lockCollection",
		"lockNamespace",
		"publishBlueprint",
		"redactJobLog",
		"redeemLocalUserCode",
		"removeCollectionSharingRule",
		"removeNamespaceSharingRule",
		"removePasskey",
		"removeUnitSharingRule",
		"replaceAgentSecret",
		"replaceTrigger",
		"resetLocalUserPassword",
		"retireBlueprintVersion",
		"retireRunner",
		"revokeRegistryRelease",
		"revokeRunnerJoinToken",
		"rotateBreakGlassPasskey",
		"rotateNamespaceIssuerKeys",
		"rotateSessionKeys",
		"rotateTrustBundle",
		"saveCollectionSharingRule",
		"saveNamespaceProxyRules",
		"saveNamespaceSharingRule",
		"saveRunnerPoolProxySettings",
		"saveTrustBundle",
		"saveUnitProxyRules",
		"saveUnitSharingRule",
		"setNamespaceOverrideSwitches",
		"setOutputSharing",
		"setOwnTokenIPAllowlist",
		"setSourceFilter",
		"signInWithPassword",
		"signInWithProviderPassword",
		"stageRegistryUpload",
		"startBackup",
		"startDriftCheck",
		"startRestore",
		"startStoreCheck",
		"sweepDeletedUnits",
		"unlockCollection",
		"unlockLocalUser",
		"unlockNamespace",
		"updateCollectionContext",
		"updateEgressAllowlist",
		"updateNamespaceContext",
		"updateNamespaceIssuer",
		"updatePlacementRule",
		"updatePreferences",
		"updateRunnerPool",
		"updateTrustRule",
		"updateUnitContext",
		"writeBlueprintDraft",
		"yankRegistryRelease",
	}
}

// takesKey reports whether the operation op has the Idempotency-Key header.
func takesKey(t *testing.T, op map[string]any) bool {
	t.Helper()

	params, ok := op["parameters"].([]any)
	if !ok {
		return false
	}

	return slices.ContainsFunc(params, func(param any) bool {
		p, isObject := param.(map[string]any)

		return isObject &&
			(p["$ref"] == "#/components/parameters/IdempotencyKey" || p["name"] == "Idempotency-Key")
	})
}

// describedWrites returns whether each operation that writes takes the
// Idempotency-Key header, by its ID.
func describedWrites(t *testing.T) map[string]bool {
	t.Helper()

	var doc struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(apidesc.Document(), &doc); err != nil {
		t.Fatalf("decode the description: %v", err)
	}

	out := map[string]bool{}

	for path, item := range doc.Paths {
		for _, method := range []string{"put", "post", "patch", "delete"} {
			op, ok := item[method].(map[string]any)
			if !ok {
				continue
			}

			id, ok := op["operationId"].(string)
			if !ok {
				t.Fatalf("%s %s has no operation ID", method, path)
			}

			out[id] = takesKey(t, op)
		}
	}

	return out
}

// TestEachWriteTakesTheIdempotencyKey fails for a new write with no
// Idempotency-Key header, and for a listed operation that takes the header now
// or that does not exist.
func TestEachWriteTakesTheIdempotencyKey(t *testing.T) {
	t.Parallel()

	writes, known := describedWrites(t), keylessWrites()

	for id, keyed := range writes {
		if !keyed && !slices.Contains(known, id) {
			t.Errorf("%s writes and does not take the Idempotency-Key header", id)
		}
	}

	for _, id := range known {
		if keyed, ok := writes[id]; keyed || !ok {
			t.Errorf("%s takes the Idempotency-Key header or is not in the description: remove it from the list", id)
		}
	}

	if len(writes) <= len(known) {
		t.Errorf("%d writes and %d listed: the test does not read the header", len(writes), len(known))
	}
}
