# Release notes: changes since the last build

OpenDustpan has no tagged release yet. This page lists the breaking changes
that the first release notes must hold.

## Breaking changes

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

### The reason of a claim release is checked

- `POST /runner/v1/claims/{operation}/release` checks a reason that is not
  `step-user-refused` or `launcher-exit`. The reason is at most 256 bytes of
  UTF-8 text with only printable characters. Earlier builds released the
  claim for any reason text and answered 204.
- A reason with CR, LF, a tab, another control character or a format
  character, or a longer reason, now answers 400 `invalid`, and the claim
  stays.
- A release with another reason writes the audit entry `claim-released`.
- What to do: send a short reason with no control characters. The runner and
  the launcher of this build send only the two refusal reasons.

### A lock of the HTTP backend stores its job

- A job token that takes the lock of a workspace through the OpenTofu HTTP
  backend now stores its job on the lock. A job token writes state only under
  a lock that names its job.
- A job ends only a lock that names its job. Before, a job in its apply phase
  could end a lock of another person when its grant had `unit:write-forced`. Now
  the answer is 403. What to do: if a job runs `tofu force-unlock` for a lock
  that it did not take, remove this step. A person ends that lock.
- A lock from an earlier build names no job. A job that holds such a lock
  during the upgrade cannot write its state or end the lock. OpenTofu shows
  `Error saving state: HTTP error: 423`, and then
  `Error releasing the state lock` with
  `Unexpected HTTP response code 403`.
- OpenTofu then writes the state to the file `errored.tfstate` in the working
  directory of the command. The server does not have this state. If the runner
  deletes the directory, the state is lost.
- What to do: wait until each job that uses the HTTP backend ends, and then
  upgrade. If a job failed in this way, do these steps as the person who
  started the job. Run `tofu force-unlock <lock-id>`, and then
  `tofu state push errored.tfstate`. The next `LOCK` that fails shows the lock
  ID.
