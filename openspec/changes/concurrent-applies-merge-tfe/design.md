## Context

concurrent-applies-merge-core adds the merge to the workspace service: the NEW method `MergeStateUpload` and the NEW sentinels `ErrBaseSuperseded`, `ErrInstanceConflict` and `ErrWholeUnitLocked`. This change connects that method to the TFE-compatible upload route, gives each sentinel its HTTP answer, and proves the path end to end with the real OpenTofu CLI.

## Decisions

1. **Drop-in call (SECURITY).** `uploadState` calls `MergeStateUpload` with the same arguments it gives `Upload` today. The service decides the path from the job stored at create. The handler reads no claim from the request. The upload routes keep the upload scope and their authentication.
2. **One mapping place.** The four answers go into `classifyMerge` before general conflict handling of internal/api/tfe/errors.go, next to the existing state-version answers. Each NEW code gets an entry in internal/errcode/catalog_stateversion.go, and `claim.ended` an entry in the NEW file internal/errcode/catalog_claim.go.
3. **JSON rendering upload.** `PUT /api/v2/json-state-uploads/{id}/{token}` stores the JSON rendering only. It takes no merge and keeps its handler with no change.

4. Configure the workspace service with the claim store used by the runner routes. GET /api/v2/workspaces/{id}/current-state-version passes the authenticated job ID to ReadStateForClaim. Scope, action and document stay the same.
5. Keep the holder, job, version and workspace in the single denial entry after capability verification. A failure to write it answers 500. The shared denial limiter counts repeats. Before verification use the installation denial recorder with subject state-upload-capability and the client limit. Never record the credential.

## Contract

Endpoints (no new route, no change of scope):

- `PUT /api/v2/state-uploads/{id}/{token}`: the answers of today, plus these four.

| Sentinel | Status | Code (NEW) | Message |
| --- | --- | --- | --- |
| `workspace.ErrBaseSuperseded` | 409 | `state-version.base-superseded` | Base state version is superseded. Replan from latest. Run `tofu plan`. |
| `workspace.ErrInstanceConflict` | 409 | `state-version.instance-conflict` | Upload changes instance <addr> also changed after the base. Replan from latest. Run `tofu plan`. |
| `workspace.ErrWholeUnitLocked` | 423 | `state-version.whole-unit-locked` | Workspace holds whole-unit lock for <case>. Run `dustpan workspace lock show <name>`. |
| `workspace.ErrClaimEnded` | 409 | `claim.ended` | Claim already ended. Run `tofu plan`. |

The table `workspace_claims` gets the column `last_client_serial`: the client serial of the last committed upload under the claim, or -1 for none. The baseline schema of both dialects changes in place. A backup leaves out the claims, so it does not hold the column. No CLI output changes.

## Risks

- A handler that reads a claim from a header, a query value or the body lets the caller pick the merge path. The hostile adapter test sends each of these.
- A missing mapping answers 500 for a refusal that a replan fixes. Each sentinel has its own table row in the adapter test.

## Layers (defense in depth)

The service and store layers are in concurrent-applies-merge-core.

| Layer | Guard | Hostile test |
| --- | --- | --- |
| adapter | HTTP adapter checks the capability, content type, size, and MD5 before the service call. At create the job comes from the job token only. At upload the job comes from the stored version and never from the request. | Send a mismatched fence, a foreign claim, a bad lineage and malformed JSON directly to the adapter and expect 409, 422 or 400 with no state change. Also send a create with the job token of a foreign job's claim, an upload for version A with the capability of version B, and a capability of a claim-bound version after the claim ended (409 `claim.ended`). |
