# TFE-compatible API

OpenDustpan works with OpenTofu through a TFE-compatible API.
OpenTofu speaks this API through its `cloud` block and its `remote` backend.
This document lists the endpoints the server supports and the ways the
behavior differs from TFE. It is checked against the route table in
`api/tfe` by a test, so the list cannot go stale.

## Endpoints

| Method | Path | Access | What it does |
| --- | --- | --- | --- |
| GET | /.well-known/terraform.json | Public | Service discovery. Advertises `tfe.v2` and `tfe.v2.1` at `/api/v2/`. Lists no `login.v1`. With a registry and a public URL it also advertises `providers.v1` at `/v1/providers/`, which `docs/reference/registry-api.md` describes. |
| GET | /api/v2/ping | Public | Liveness probe. Sets `TFP-API-Version: 2.5`. |
| GET | /api/v2/organizations/{organization}/entitlement-set | Token, `namespace:read` | Reports `operations: false`. OpenTofu runs plans locally. |
| GET | /api/v2/organizations/{organization}/workspaces/{workspace} | Token, `unit:read` | Reads one workspace by name. Unknown names answer 404. |
| POST | /api/v2/organizations/{organization}/workspaces | Token, `unit:manage` | Creates one workspace. Duplicate names answer 422. |
| DELETE | /api/v2/organizations/{organization}/workspaces/{workspace} | Token, `unit:manage`, and `unit:delete-forced` for a workspace with resources | Soft-deletes one workspace: it leaves every route and list, its name is free at once, and its state stays until the final delete. Answers 204. A workspace whose state lists managed resources, or whose state the server cannot read, needs `unit:delete-forced`: without it, the answer is 403 with `workspace.delete-override`. A locked workspace answers 409, and so does a state that changes during the delete (`workspace.state-changed`). An unknown name answers 404. When the budget of `--max-body-bytes-in-flight` has no room for the read of the state, the answer is 503 with `Retry-After`. |
| GET | /api/v2/workspaces/{id} | Token, `unit:read` | Reads one workspace by ID. Unknown IDs answer 404. |
| GET | /api/v2/organizations/{organization}/workspaces | Token, `namespace:read` | Lists the workspaces of one namespace the caller may `unit:read`. Supports the search query. `page[size]` caps at 100. |
| POST | /api/v2/workspaces/{id}/actions/lock | Token, `unit:write` | Locks one workspace for the caller. Locked workspaces answer 409. |
| POST | /api/v2/workspaces/{id}/actions/unlock | Token, `unit:write` | Releases the caller lock. Another holder answers 409. |
| POST | /api/v2/workspaces/{id}/actions/force-unlock | Token, `unit:write-forced` | Releases the lock whoever holds it. The body is optional, and `tofu force-unlock` sends none. A body can hold `data.attributes.reason` (1 to 500 Unicode code points, with no control character, format character or line or paragraph separator), `data.attributes.lock-id` and `data.attributes.lock-holder`. The reason goes to the audit entry of the release. When the body names a lock ID, and the lock of the workspace has another ID or another holder, the answer is 409 and nothing changes. A `lock-holder` without a `lock-id` answers 422, and so does a reason that is too long or holds a control character. Unlocked workspaces answer 409. A client-encrypted state keeps its lock (409) unless both forced-write switches are on. |
| GET | /api/v2/workspaces/{id}/override-switches | Token, `unit:read` | Reads the unit switches `allow-forced-writes` and `allow-unlocked-writes`. Both are off by default. An override needs the namespace switch and the unit switch. |
| PUT | /api/v2/workspaces/{id}/override-switches | Token, `unit:set-overrides` | Sets the unit switches from a JSON body with the same two booleans. An empty or malformed body answers 400 and changes no switch. A change writes one audit entry with the old and the new values. |
| GET | /api/v2/workspaces/{id}/current-state-version | Token, `unit:read` | Reads the current state version. Workspaces without state answer 404. |
| GET | /api/v2/state-versions | Token, `unit:read` | Lists the finalized state versions of the filtered workspace, newest first. Needs `filter[organization][name]` and `filter[workspace][name]`. Supports `page[number]` and `page[size]`. Each entry holds the attributes of the single read, described in the next row. |
| GET | /api/v2/state-versions/{state_version_id} | Token, `unit:read` | Reads one finalized state version. Other versions answer 404. The document holds holder (the lock holder at declare, empty when nobody held the lock), force, restored-from (empty unless a restore), fence-by (the subject of the force-unlock that wrote this fence version, empty otherwise) and unlocked-write (true for a version declared without the lock). |
| GET | /api/v2/state-versions/{state_version_id}/download | Token, `unit:read` and `unit:read-secrets` | Downloads the state document as JSON, with `Cache-Control: no-store`. Writes an audit entry of the kind `reveal` for a person and `tool-operation` for any other caller, before the first byte. |
| GET | /api/v2/state-versions/{state_version_id}/resources | Token, `unit:read` | Lists the masked resources of one finalized state version with `page[cursor]` and `page[size]` and `filter[q]` as a substring of the address or the type: type `state-version-resources` with `address`, `type`, `provider`, `module` and `changed`. Paging applies after the filter. `meta` holds the next cursor and `incomplete`. A state the client encrypted answers 409. |
| GET | /api/v2/state-versions/{state_version_id}/resources/{address} | Token, `unit:read` | Reads one masked resource by address (path-escaped): its instances with masked `attributes` and the `masked` value paths. Unknown addresses answer 404. A state the client encrypted answers 409. |
| GET | /api/v2/workspaces/{workspace_id}/state-at/{at} | Token, `unit:read` | Reads the masked state that the workspace held at the time `at`, in Unix milliseconds: the finalized state version with the latest finalize time at or before `at`. Each finalize gets a later time than every earlier finalize of the workspace, so an `at` at or after the latest finalize reads the current state version. A pending state version does not count. `data` is that state version. `included` holds a page of its masked resources as the resource list does, with `page[cursor]`, `page[size]` and `filter[q]`. `meta` holds `finalized-at` in Unix milliseconds, `requested-by` as the lock holder when the client declared the version (an empty `requested-by` means that nobody held the lock, as with `allow_unlocked_writes`), `next-cursor`, `incomplete`, `opaque`, `name-at-time` (the name of the workspace at `at`) and `current-name` (its name now). The server omits a name that it does not know, for example for a workspace that it created before it kept the inventory change log. A state the client encrypted answers 200 with `opaque` true and no resource. A time before the first finalized state version answers 404, and the text names the time of the first one. An `at` that is not Unix milliseconds answers 422. |
| POST | /api/v2/state-versions/{state_version_id}/actions/reveal | Console session with a recent sign-in, `unit:read` and `unit:read-secrets` | Reveals the plain value at one value path of a finalized state version: the body is a JSON:API document holding `path`, and the answer holds the plain `value` in a JSON:API document. The path must be in the `masked` set of the version, else the call answers 404. An access token answers 403 and a session with an old sign-in answers 401. Both answers hold the error code `mfa.fresh-step-required`, and the answer of an old sign-in also holds `meta.reauthenticate`, the path that starts a new sign-in. Each refusal writes an audit entry of the kind `reveal` with the outcome `failure`. The call answers `Cache-Control: no-store` and writes one audit entry of the kind `reveal` before it answers. A state the client encrypted answers 409. The call reads the state in three passes and keeps the instance out of memory, with two limits. If the `sensitive_attributes` of the instance are over 1 MiB (1048576 bytes), the call answers 413. If the marks of the instance nest, end on one value, or go through a dynamic wrapper, the call needs the full instance, and it answers 413 for an instance over 4 MiB (4194304 bytes). |
| GET | /api/v2/state-versions/{state_version_id}/diff | Token, `unit:read` | Diffs two finalized state versions of one workspace with `from` and `page[cursor]` and `page[size]`: the path version is the `to` side. Type `state-version-diffs` with `added`, `removed` and `changed` (`address`, `changed-paths`, `changed-secrets`). `meta` holds the next cursor and `incomplete`. A `from` version of another workspace answers 404. A state either side encrypted answers 409. |
| GET | /api/v2/workspaces/{id}/current-state-version-outputs | Token, `unit:read-outputs` | Reads the outputs of the current state. A sensitive output has no value in the list. |
| GET | /api/v2/state-version-outputs/{output_id} | Token, `unit:read-outputs`; for an output of the current state version, `unit:read-secrets` for a sensitive output; for an output of an older state version, `unit:read`, and `unit:read-secrets` for a sensitive output | Reads one output by ID. Unknown outputs answer 404. |
| POST | /api/v2/workspaces/{id}/state-versions | Token, `unit:write` | Declares a state version. The caller must hold the lock. A full body budget answers 503 with `Retry-After: 1`. |
| POST | /api/v2/state-versions/{state_version_id}/actions/restore | Token, `unit:write` | Makes the version current again as a new, forced version. Unknown versions answer 404. Another holder answers 409. |
| PUT | /api/v2/state-uploads/{id}/{token} | Capability URL, no sign-in | Uploads the state document. The token is single use. The server checks the upload capability before it reserves budget, so a wrong capability never holds budget. A full body budget answers 503 with `Retry-After: 1`. An upload with large outputs asks for more budget as the outputs grow. It answers 503 with a Retry-After of 1 to 3 seconds when the budget has no room. It answers 413 when the upload can never fit the budget. Raise `--max-body-bytes-in-flight` to fit such an upload. |
| PUT | /api/v2/json-state-uploads/{id}/{token} | Capability URL, no sign-in | Accepts the JSON rendering, keeps only the JSON Pointer paths that `sensitive_values` marks, and discards the rest. The token is single use. The server checks the upload capability before it reserves budget, so a wrong capability never holds budget. A full body budget answers 503 with `Retry-After: 1`. |
| POST | /api/v2/agent-pools/{id}/authentication-tokens | Token, `namespace:manage-runners` on the namespace of the runner pool | Refuses each TFE agent token create and stores no token. A runner joins a pool with a one-use join token. An unknown pool ID answers 404. A caller without the action answers 403. A caller with the action gets 403 with the code `runner.tfe-agent-token-refused` and the route that creates a join token, `POST /api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/join-tokens`. The refusal writes an audit entry. |

## Differences from TFE

The server keeps remote state and locks for local execution only.

- Execution is always local. The entitlement set reports `operations: false`.
- Every workspace reports `execution-mode: local`. The server runs no plans.
- Remote runs are out. There are no runs, no agents, and no policy checks.
- `tofu login` is out. The discovery document lists no `login.v1` service.
- Sign-in uses a static access token. The CLI sends it as `Bearer`.
- The token comes from the `cloud` block, a `credentials` block in the CLI
  configuration, or `TF_TOKEN_<host>`.
- An organization is a namespace. Unknown names answer 404.
- Unknown workspace and state version IDs answer 403 for a caller without
  rights, 404 otherwise, so the absence does not leak.
- The server never creates a namespace on its own.
- Workspace names are unique within one namespace. The ID has the prefix `ws-`.
- Rename is out. Delete is out.
- Workspace tags are out. The tag filter on the list is ignored.
- Variables are out. VCS-driven workspaces are out.
- Runs, run triggers, and notification settings are out.
- State upload uses capability URLs served by the API itself.
- The upload PUTs carry no `Authorization` header.
- There is no inline state fallback and no presigned object-storage URL.
- The lock request carries no client lock ID. The server mints the lock ID.
- The lock records the subject of the caller as the holder.
- A lock taken with no token that a caller releases through TFE with a token
  answers 409. Force-unlock still releases it.
- A lock conflict answers 409. The detail holds `is locked by User` and the
  holder.
- A stale serial answers 422. Another lineage answers 422.
- A force upload skips the lineage check and the serial check.
- A force upload never skips the lock check.
- Errors are JSON:API documents with `status`, `title`, and `detail`.
  Some errors also hold the JSON:API member `code`, a stable machine code.
  Today these codes exist: `workspace.not-locked` (a force-unlock of a workspace
  that is not locked), `workspace.lock-mismatch` (the `lock-id` or the
  `lock-holder` of a force-unlock differs from the lock of the workspace) and
  `workspace.client-encrypted` (the server cannot do the action because the
  client encrypted the state). All three answer 409. A gate or an access limit
  that refuses a lock, a force-unlock, a restore or a workspace removal answers
  403 with the code `gate.denied`, `gate.limited`, `gate.limit-principal`,
  `gate.rule-failed` or `gate.unavailable` (see
  [Gates and access limits on state writes](guides/state-write-gates.md)).
- A 403 for a missing action names the action in its `detail`.
- The workspace document holds `attributes.lock-id`, the ID of the current
  lock, or an empty string when the workspace is not locked.
- The attribute `permissions.can-force-unlock` is true when the caller has
  `unit:write-forced` on the workspace. It does not read the forced-write
  switches.
- The media type is `application/vnd.api+json`.
- The masked resource routes answer the structure of a state version with
  each secret value as a marker holding its value path: outputs with
  `"sensitive": true`, paths in `sensitive_attributes`, and paths the kept
  `json-state` marks name. A version with no kept marks masks every
  attribute value of each resource instance. Only the reveal call, the
  download, and the single output route answer a secret value, each with
  `unit:read-secrets`; the reveal call writes one audit entry of the kind
  `reveal` before it answers. No other route answers a secret value,
  ciphertext, or sealed bytes.
- A state that the client encrypted answers 409 with `encrypted-by-client`
  on the resource routes. The outputs list still works for it.
- The diff answers the added, removed and changed resources by address with
  the resource-relative value paths of each change. A secret value is never
  in the diff: a changed, added or removed sensitive value is one path in
  `changed-secrets`. A path is sensitive when the masked read would mask it
  on either side. A `from` version of another workspace answers 404 as if it
  did not exist. A state either side encrypted answers 409.

## One token for each CI job

Give each CI job or runner that writes OpenTofu state its own token. The
server checks the lock holder by subject, and two clients that use one token
are one subject. So a client that shares the token of the lock holder can
write state under that lock, for example with `tofu apply -lock=false`, and
the server cannot refuse it. With distinct tokens, the server answers 409
with `is locked by User` and the holder. ADR 25 decided this rule. RFC 63
holds the open question of a stronger check.

Each token in `DUSTPAN_ADMIN_TOKEN` or in the token file signs in as its own
subject: `admin`, `admin-2`, and so on. These limits apply today:

- Each token is a full administrator.
- The server reads the tokens only when it starts. A change to the list
  needs a restart.

Scoped access tokens are RFC 20. The
[configuration reference](reference/configuration.md) lists the token
settings. See [ADR 25](adr/0025-opentofu-through-the-tfe-compatible-api.md),
[RFC 63](rfc/0063-workspace-lock-holder.md) and
[RFC 20](rfc/0020-access-tokens.md).

## State at rest

The server seals each new state blob and each new outputs document with the
data key of the workspace scope, under the key-encryption key in
`DUSTPAN_KEY_ENCRYPTION_KEY` or the file in
`DUSTPAN_KEY_ENCRYPTION_KEY_FILE`. The MD5 and the size of a state version
stay those of the plain bytes. A download answers the same bytes the CLI
sent. A lost key means lost OpenTofu state, and nobody can recover it. A
backup holds the sealed bytes: keep the key apart from the backup target.
