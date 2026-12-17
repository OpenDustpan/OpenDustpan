## Context

Merge commit logic, parent assignment, serial assignment, fence check, and sealed detection live in concurrent-applies-merge-core. This part records the committed result so history stays complete, audit stays traceable, and sealed bytes stay sealed.

## Decisions

1. **Record parent and claim on the version.** Store parent version ID, base version ID and claim ID on each new state version row in SQL in the baseline in name order. History reads these stored fields and shows them. Audit writes one immutable entry per merge commit with the parent, base, claim and job IDs in the same fenced transaction. Tool-compatible documents keep their shapes. Claim display lives in the tool-neutral history view.
2. **Server-built record with opaque sealed bytes.** Build the merge record in the server from committed rows only. Never accept a client-supplied merge record. Treat sealed state bytes as opaque. Audit holds identifiers and masked values only, never plain secrets.

## Structure

The SQL adapters read the live claim and stored actor inside the transaction. The internal store codec accepts only identifiers and time in MergeRecord. Its Entry method refuses an incomplete trace.

## Risks

- History shows two versions with no claim link and users cannot trace which claim made which version.
- Audit misses one parent and review cannot prove both applies merged.
- Secret plain text leaks into the merged audit entry or into history output.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | Port adapter rejects a merge record with missing parent IDs, missing claim IDs, or non-opaque secret bytes before the service call. | Send a merge record with a plain secret directly to the adapter and prove the adapter refuses it even if the service were bypassed. |
| service | The adapter builds the audit entry from the locked rows, commits version rows with the merged audit entry in one fenced transaction, and fails closed on unsealed output. | Fail the audit write after the version write and prove the store holds no new version. Restart before commit and prove no partial record. |
| HTTP handler | HTTP handler checks unit read action for history and audit read action for the merged entry, on the namespace object, and returns 403 on denial. | Request history and the merged entry without the action at each handler and prove 403 even if the service would allow it. |

## Contract

- SQLite and PostgreSQL add parent_version_id, base_version_id and claim_id to state_versions. Each is TEXT NOT NULL DEFAULT ''. The existing origin_job identifies the job. The parent is the previous current version for every commit. Base and claim are empty for ordinary writes.
- GET /api/dustpan/v1/namespaces/{namespace}/units?at={time}&history={unitID} includes versions on the selected workspace. The caller needs namespace:read and unit:read. A denial of the selected workspace returns 403. The newest 100 versions through the RFC 3339 time appear first. For an earlier page, use the last finalizedAtMs as at and drop the IDs already read, because two versions can share one millisecond. Each item has id, parent, base, claim, job and finalizedAtMs (Unix milliseconds). Tool-compatible documents stay unchanged.
- GET /api/audit/entries?organization={namespace}&claimID={id} selects merge entries on each audit page. Continue with nextPageToken even for an empty page. The namespace audit action and paging stay unchanged. One successful unit:write per merged version carries its version, job and changes for baseVersionID, claimID and parentVersionID. The shared base links related commits. No later commit edits an earlier entry.
