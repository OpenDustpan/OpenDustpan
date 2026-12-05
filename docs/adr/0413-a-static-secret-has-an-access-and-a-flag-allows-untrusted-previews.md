# 413. A static secret has an access, and a flag allows untrusted previews

Status: accepted · 2026-12-05. Records a decision of the project owner of 5 December 2026, relayed by the lead, and one decision of the lead

Changes:

- Extends ADR 203 decision 6: the server exports a static secret only to an open with the access of the secret. A plan never gets a write-only secret.
- Extends ADR 201 decisions 6 and 7: an entry can carry an access. A read entry or a login block can carry the flag "allowed for untrusted previews".
- Extends ADR 412: closes the credential question of its "Not decided here".

## Context

ADR 203 decision 6 says: "The plan phase opens with the access `read`, and the apply phase with `write`."

A login block can give a role for each access (ADR 201 decision 2, ADR 200). A static secret has no such role. A plan that opens the profile can read each static secret of it.

Some tools cannot tell a preview from an update. With such a tool, teams split their credentials into separate environments. They then select the environment outside the tool, for example `env open | preview/up`. The credentials then leak into a subshell.

OpenDustpan knows the phase at the open. So the server can select the credential for the phase, and a team needs no selection outside the tool.

RFC 143 asks how an untrusted ref can preview a unit whose profile holds a static key (open question 1, also QRU-2). ADR 412 keeps open the credential that a review unit runs with, until the owner answers QRU-2. On 5 December 2026 the owner answered it.

## Decision

1. **A static secret has an access (owner, 2026-12-05).** A static secret in a profile can carry `access: read` or `access: write`.
   - The server exports it only to an open with that access. The plan phase opens with read, and the apply phase opens with write (ADR 203 decision 6).
   - This extends the role for each access of login blocks (ADR 201, ADR 200) to static values.
   - So one profile for each unit can hold the shared config, a read credential and a write credential.
   - A plan never receives a write-only secret.
2. **The flag "allowed for untrusted previews" (owner, 2026-12-05).**
   - The flag sits on read entries: a static entry or a login block.
   - The profile owner sets it. Setting the flag writes an audit entry.
   - The server judges nothing about the key.
   - A flagged entry previews under the input-path rules of RFC 143.
   - An unflagged entry previews an untrusted ref only after a preview approval.
   - A write entry never reaches a plan.
3. **The proxy (owner, 2026-12-05).** The docs and the console recommend the job proxy. The proxy is never required.
4. **Several profiles (owner, 2026-12-05).** A team can still split its credentials into several profiles through imports (ADR 201). It does not have to.
5. **QRU-2 is closed (owner, 2026-12-05).** A review unit runs with the preview entries of its source unit: the read entries with the flag.
6. **A static secret with no access (lead, 2026-12-05).** A static secret with no access goes to plans and to applies.
   - The flag is the gate for untrusted previews. An unflagged entry already needs a preview approval. So this default does not open the untrusted path.
   - A trusted plan runs only protected code.
   - The API shows the effective access of each entry, for example `read+write (default)`.
   - A profile can hold entries with `access: write` and entries with no access. Then a read of the profile carries a warning, for example "3 entries have no access. Plans receive them."

## Not decided here

- The names and the syntax of the access and of the flag in the profile document. The OpenSpec change gives them, inside the entry rules of ADR 201.

## Consequences

- One profile for each unit can serve the plan and the apply. The plan never gets the write credential.
- RFC 143 has no open question now.
- ADR 412 has no open credential question now.
- The OpenSpec change for previews of untrusted refs and for review units uses this ADR.
