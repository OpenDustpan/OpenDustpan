---
version: 1
---

Issue: #2184.

## Why

Persona: operator who runs several `opendustpan serve` processes on one PostgreSQL database, for example with the Helm chart.

Each start makes a new random instance ID, and the version row of the process uses it. A clean stop deletes the row. A SIGKILL, an out-of-memory kill or a container restart leaves the row for good. A later contract migration refuses to run while any row is below its minimum binary version, so a rolling upgrade fails until the operator deletes old rows by hand.

The path after this change:

1. **Docs page.** The operator reads "Give each instance a stable name" in `docs/guides/several-instances.md`.
2. **Flag.** The operator sets `--instance-name` (`DUSTPAN_INSTANCE_NAME`) for each process. The Helm chart sets it to the pod name.
3. **API.** After a crash and a restart with the same name, `GET /api/server/instances` lists one row for the name.

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The name is not allowed. | The start stops before the database opens: `invalid --instance-name (DUSTPAN_INSTANCE_NAME): use 1 to 64 lowercase letters, digits, '.' and '-', start and end with a letter or a digit, and do not start with 'ins-'`. | `opendustpan serve --help` |
| A pod moved to another node, so its new name leaves the row of the old name. | The row stays in the list. | `DELETE /api/server/instances/{id}` |

## Evidence

- The ID is random at each start. Proof: `rg -n 'instance.NewID\(\)' cmd/opendustpan/main.go` prints `727:	f.instanceID = instance.NewID()` on main at `3ce8086`.
- The store replaces a row with the same ID. Proof: (read only) `pkg/installation/instances.go` says "A row with the same ID is replaced, so a process that starts again with its ID writes one row."
- The list and the delete of a row exist on main (owner comment on #2184, 2026-11-07): (read only) `internal/api/server/instances.go`.
- The instance ID is also the owner of the claims and the holder of the leases. Proof: `rg -n 'cfg.instanceID' pkg/dustpan --glob '!*_test.go'` prints `auditchain.go:379`, `auditsinks.go:58`, `instances.go:48`, `schedules.go:71` and `workerwatch.go:93`.

## Fix boundary

- Add the flag `--instance-name` (`DUSTPAN_INSTANCE_NAME`, file key `instance-name`). The default is empty: the version row uses the instance ID, as before. The start entry and the start log show the effective value.
- The version row uses the name in place of the instance ID. The instance ID stays the subject of the audit entries, the owner of the claims and the holder of the leases, and it stays new at each start.
- Check the name with one allowlist in three layers: the flag check of `serve`, `NewServer` (`dustpan.WithInstanceName`) and the store (`installation.Instance.Validate`, on main).
- The Helm chart sets `DUSTPAN_INSTANCE_NAME` from `metadata.name` through the Downward API.
- When a start replaces a row with the same name, the server writes one INFO log line with the start time and the version of the replaced row.

Out of scope:

- The expiry of a row. ADR 72 decision 11 says the row "is not a liveness lease". An expiry needs an RFC.
- The `dev` command. It runs one process.

## ADR check

**ADR 72: Scale out on one database with durable operations** (not owner-tagged). Changed by: ADR 73 (decision 7), ADR 75, 103, 126, 151, 166, 240, 249 (extends decision 11: the version row records the components), 280, 298. Current rule: "this ADR, with ADR 73, 75, 103, 126, 151, 166, 240, 249, 280, 298".

- Decision 11 quote: "Each instance writes one row with its binary version and start time at start-up, and a clean stop deletes it. The row is not a liveness lease: nothing renews it, and nothing reads it to decide that an instance is live."
- Effect: the change keeps the row a record. It changes only which ID the row uses. No lease, no renewal and no expiry.

**ADR 298: PostgreSQL failover readiness** (not owner-tagged). Quote: "The rule needs one stable owner for each process. ... `NewServer` sets one random instance ID at each start of the process when the embedder gives none. `durableOwner()`, `auditChainOwner()`, every runner and the heartbeat use that ID."

- Effect: a crash counts only when the next start has another owner. So the name never becomes the owner of a claim or the holder of a lease. The instance ID stays new at each start.

**ADR 63: Installation settings** (not owner-tagged). Changed by ADR 124 (decision 1). Decisions 9 and 10: the instance ID is the subject of the reload entry and the start entry. Effect: unchanged. The start entry also holds the new setting with its effective value.

## Open questions

Open questions: none.

Considered and answered:

- Flag or row expiry? The issue gives both. Expiry conflicts with "not a liveness lease" (ADR 72 decision 11) and needs an RFC. The flag fits the ADR, and the store already replaces a row with the same ID.
- One stable ID for everything, or a name for the row only? ADR 298 needs a new owner at each start, so a crash counts. A shared ID would also let two processes with one name share a lease. So the name is for the row only.
- Can the server detect two live processes with one name? No: a restart after a crash and a second live process look the same to a row that is not a lease. The server logs the replaced row, and the docs page says to give each process its own name.
- Default to the hostname? No. Two processes can have the same hostname, and the package `internal/instance` says that a hostname "changes, and two instances can have the same one". The default stays the random instance ID.
