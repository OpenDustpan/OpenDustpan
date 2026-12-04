## Context

Two runner jobs apply disjoint changes to one workspace at the same time. Each job planned from a named base. The server serves that base and merges each upload without a lost resource.

## Decisions

1. **Serve base per claim.** Serve reads under a claim from the named base state version, never from latest. Reads without a claim return latest. A request names its claim through the job token (ADR 369 decision 1). Decision 4 says how an upload reaches the merge path.
2. **Merge per instance with atomic commit.** Merge uploads one resource instance at a time and commit with compare-and-swap on the serial in one fenced transaction. A conflict on one instance refuses the whole upload. A failed merge writes nothing.
3. **Write the merged state through the existing path.** The merged state is stored through the streamed-write path of the workspace service (`copyBlob` and `storeContent`), which records the MD5 of the content. The merge adds no new MD5 call site.
4. **The create call binds the claim to the state version (SECURITY).** The route `POST /api/v2/workspaces/{id}/state-versions` (`createStateVersion`, the authorized scope) carries the job token in the Authorization header and passes the job token ID of the principal through `workspace.WithJob` to `BeginStateInCollection`. The upload routes `PUT /api/v2/state-uploads/{id}/{token}` and `PUT /api/v2/json-state-uploads/{id}/{token}` are the upload scope: the capability in the path is the credential, the real OpenTofu CLI sends no Authorization header on that PUT, and no authorizer runs. So the upload cannot name a claim, and the create call decides the path.
   - At create, if the principal is a job token and the job holds an accepted apply claim on that workspace, the pending state version stores the ID of that claim and the ID of its base state version. The server writes both values at create. A header, a query value or a body of the upload request never selects the path.
   - The upload routes keep the upload scope and the capability as the credential. Their authentication does not change. `uploadState` reads the claim binding from the stored pending version. For a version with a claim binding it calls the NEW method `MergeStateUpload(ctx, wsID, jobID, content)` of the workspace service. A version with no claim binding takes the existing path with no change: this adds no case to the six whole-unit cases and takes none away (ADR 368 decision 7). A job token with no accepted claim at create keeps the existing whole-unit-lock path.
   - Precedence: for one version, the claim-bound merge beats the plain capability upload. There is no other precedence rule. A capability minted at create for a claim-bound version cannot write unmerged state.
   - Liveness: the upload checks in its commit transaction, with the namespace fence, that the claim is still live (ADR 368 decision 4). An ended claim answers 409 with the code `claim.ended`. A superseded base answers 409 `base-superseded`. An instance conflict answers 409 `instance-conflict`. A strict case that holds the whole-unit lock answers 423 `whole-unit-locked`. A wrong capability answers 403 and a checksum mismatch answers 422 (both exist today). Malformed JSON answers 400 or 422. A failed merge writes nothing.
   - Idempotency: a retry of a finalized claim-bound upload with the same capability and the same content answers 200, with no second merge and no second serial (ADR 26 decision 7). The server stores the merged result with the version at finalize, and a replay returns it. A retry with different content gets the existing refusal.
   - The JSON rendering upload keeps discarding the rendering and takes no merge path.
   - PM decision, rule 16. Benchmark: the S3 presigned-URL pattern. The authenticated call mints a URL bound to the principal and the scope, and the URL carries no more authority than the mint.
   - Review: this change touches the credential path of a tool-compatible API. It is a SECURITY change. It needs the extra Claude Opus security review (rev2) on the exact head before the merge queue.

## Structure

Unexported type claimMerge with fields claimID, baseID, baseSerial, and claimFence and constructor newClaimMerge that checks accepted claim state, workspace identity, base presence, and fence before merge.

## Risks

- A merge that reads latest instead of base breaks plan safety.
- A non-atomic commit leaves a half merged state.
- A missing fence check lets a stale job overwrite a new state version.
- A path choice that the upload request makes lets a caller of the unauthenticated upload route pick the merge path or skip it. Decision 4 stores the choice at create.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| adapter | HTTP adapter checks claim identity, workspace identity, fence, content type, size, and MD5 before the service call. At create it binds the claim from the job token only. At upload it reads the binding from the stored version and never from the request. | Send mismatched fence, foreign claim, bad lineage, and malformed JSON directly to the adapter and expect 409, 422, or 400 with no state change. Also send a create with the job token of a foreign job's claim, an upload for version A with the capability of version B, and a capability of a claim-bound version after the claim ended (409 `claim.ended`). |
| service | Service checks accepted claim state, base presence, strict cases, empty upload, per-instance conflict, and serial nextness before commit. `MergeStateUpload` checks that the claim of the stored binding belongs to the job and the workspace. | Replay an expired claim, an upload outside the claim, a same-instance double change, and a replay of a finalized upload with changed content directly to the service and expect refusal. |
| store | Store keeps the claim ID and the base ID with the pending version, written at create. It commits blob reference, merged state, and next serial in one fenced transaction with compare-and-swap on current serial, and checks in that transaction that the claim is live. | Run two concurrent commits from the same current serial and prove only one wins; kill the process mid-merge and prove no half state appears; end the claim between create and commit and prove the commit fails with `claim.ended`. |
