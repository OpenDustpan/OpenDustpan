# Release notes: changes since the last build

OpenDustpan has no tagged release yet. This page lists the breaking changes
that the first release notes must hold.

## Breaking changes

### A job can release only its own lock

An ordinary unlock of a lock that does not name the job now returns 403
instead of 409 through the TFE-compatible API. Do not retry it with a job
token or run `tofu force-unlock` in a job. Ask a person to check the
resources and release the lock outside the job.

### One baseline migration for each database

- The 64 numbered migrations of each store dialect are now one baseline
  migration, `0168_baseline.sql`, in `internal/store/sqlite/migrations/` and
  `internal/store/postgres/migrations/`.
- Until the first tag, a change to the schema edits the baseline in place.
- The server records the SHA-256 of each migration. It refuses at start a
  database that records another SHA-256 or another name for the same
  version, and changes nothing in it. The error is
  `database schema and binary have diverged`.
- A database from the earlier numbered migrations records a schema version
  below 168. The server refuses it with `database schema version N is older
  than baseline schema version 168`.
- A backup of an earlier build does not restore.
- What to do:
  - For `serve`, restore a backup of the same build, or set `--database` to a
    new database. Run tagged releases only. An untagged build has no upgrade
    path.
  - For `dev`, run `opendustpan dev reset`. It keeps the old data as
    `dev.db.reset.bak` and `blobs.reset.bak` in the data directory.

### `opendustpan dev reset`

- A new command starts a dev data directory again on an empty database. It
  works only on a database that `opendustpan dev` made, and it keeps the
  data of the last reset. Nothing resets a database on its own.

### The API description keeps one version

- Until the first release, `info.version` of the API description stays at
  one value. A change of the description does not change it.
- The tool-neutral API under `/api/dustpan/v1` can change in a way that breaks
  a client before 1.0, and its path stays the same. These release notes list
  each break.
- The Pulumi Cloud-compatible API, the TFE-compatible API and the OpenTofu
  HTTP backend do not change.

### The audit list pages with a token

- `GET /api/audit/entries` no longer reads `page[number]` and `page[size]`, and
  its answer no longer holds `total`. A request with an old name answers 400
  with `request.invalid-query`.
- The list reads `pageSize` (1 to 200, 50 by default) and `pageToken`. The
  answer holds `entries`, `nextPageToken` and `pageSize`. `nextPageToken` is the
  empty string on the last page.
- A page costs the same at any depth: the server runs no count and no offset.
- What to do: page with `nextPageToken` until it is empty. For a count of the
  entries, use the chain check, `GET /api/audit/check`, which reports the
  number of entries that it checked.

### The runner protocol ignores unknown fields

- Each path of `/runner/v1` ignores a field of a request that the server does
  not know. Earlier builds answered 400 `invalid`. A wrong name of a field now
  reads as a missing field. A body can have at most 256 unknown fields,
  with values of 64 KiB together.
- `POST /runner/v1/session/steps/{step}/end` answers 400 `invalid` when the body
  has no `exitCode`. Earlier builds read a missing `exitCode` as 0.
- What to do: send `exitCode` in each step end. The launcher of this build
  always sends it.

### The reason of a claim release is checked

- `POST /runner/v1/claims/{operation}/release` checks a reason that is not
  `step-user-refused` or `launcher-exit`. The reason is at most 256 bytes of
  UTF-8 text with only printable characters. Earlier builds released the
  claim for any reason text and answered 204.
- A reason with CR, LF, a tab, another control character or a format
  character, or a longer reason, now answers 400 `invalid`, and the claim
  stays.
- A release with another reason writes the audit entry `claim-released`.
- The reasons `image-pull-failed`, `sandbox-start-failed` and `work-refused`
  are now refusals, as `step-user-refused` is. The third refusal of a phase
  fails the phase. With an `exitCode`, they answer 400 `invalid`.
- What to do: send a short reason with no control characters. The runner and
  the launcher of this build send only `step-user-refused` and `launcher-exit`.

### The end of a passkey sign-in needs the cookie of its start

- `POST /api/dustpan/v1/sign-in/passkey/begin` stores no challenge. It sets the
  sealed cookie `__Host-dustpan_passkey`, and
  `POST /api/dustpan/v1/sign-in/passkey/finish` refuses a request without it.
- The counts of open sign-in challenges for each source address, each site
  group and the installation are gone, with the error code
  `mfa.sign-in-source-limit`. The budgets of each source address stay.
- The schema baseline of both databases changes.
- What to do: a browser needs no change. A client that is not a browser must
  send the cookie back. For a `dev` database, run `opendustpan dev reset`.

### Bad requests from an address do not stop its passkey sign-ins

- The start of a passkey sign-in never answers 429. After 30 starts of one
  address, the server slows each start by 1 second.
- `POST /api/dustpan/v1/sign-in/passkey/finish` answers 429 only to a request with
  no valid, unused challenge. Each challenge gives one try.
- The finish has a new answer: 503 with the error code `mfa.sign-in-busy` and the
  header `Retry-After`. The same response can be sent again.
- `GET /api/dustpan/v1/settings` has the new fields `clientAddress` and
  `passkeySignInLimits`.
- The server writes a warning when a peer that is not a trusted proxy sends a
  forwarding header.
- What to do: read `clientAddress.untrustedForwarder`. If it shows your reverse
  proxy, add the proxy to `--trusted-proxies`.

### A stored secret of a profile is bound to its entry

- The save writes an ID into each entry and each block of `providers`. A
  `$sealed` text counts as the same secret only with the same `$id` and the same
  `$access`.
- These actions now need `profile:open` as well as `profile:write`: a rollback or
  a tag move to another value of a secret, a new tag on a revision with a secret,
  a save of a `$sealed` text without its `$id`, and the first change of a profile
  that has a secret and no IDs. A retract that moves a tag to another value,
  another ID or another access of a secret needs `profile:open` as well as `profile:manage`.
- A `$sealed` text that is not canonical base64 answers 400 with
  `profile.invalid`.
- What to do: read the profile again before you edit it, and keep the `$id`
  lines. Give `profile:open` to a principal that moves tags to new secrets.

### Each runner must have the release of the server

- The version of a phase is now 3, because a phase can carry the profiles of
  its job. A launcher of an earlier build reads at most version 2. The server gives it
  no phase, and the job stays `queued`.
- What to do: update each runner and its launcher together with the server.
