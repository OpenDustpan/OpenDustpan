# 487. Lost key-encryption keys: narrow startup and restore exceptions for historical payloads (owner)

Status: accepted · 2026-12-31. The project owner approved this decision on 31 December 2026

Changes:

- Changes ADR 151 decision 9: a start accepts an exact lost key ID under the narrow limits of this decision.
- Changes ADR 217 decisions 21 and 23: a restore accepts an exact lost key ID under the same narrow limits.

## Context

ADR 23 decision 3 refuses a start when the server does not hold a needed key.
ADR 151 decision 9 counts item key wrapper IDs in that start check. ADR 217
decision 23 needs the key-encryption key for a restore. ADR 217 decision 21
needs the old key for a backup made before a rotation.

An installation can hold item keys under a key-encryption key that nobody
holds. Some of these items are historical payloads: an event log of an ended
update, an obsolete plan or a job log. The project owner approved separate
startup and restore exceptions for lost keys on 31 December 2026. Refusal
stays the default. The exception is narrow. Each decision below gives its
limits.

## Decision

1. **Default refusal (owner, 2026-12-31).** ADR 23 decision 3, ADR 151
   decision 9 and ADR 217 decision 23 stay the rule. The server refuses a
   start and a restore when it does not hold the key of a wrapped record. It
   accepts a lost key only under the narrow exceptions below. It never waives
   a key that protects state, secrets, an active plan, installation or
   namespace data keys, unknown material or a mixed use. A key kind or a
   content label alone is not sufficient.
2. **Startup needs the exact lost key ID (owner, 2026-12-31).** A start
   accepts a lost key only when the startup configuration names the exact
   lost key ID. Each start while the key is missing needs the exact ID. A
   stored record from an earlier start or a restore does not replace it. A
   wildcard, a prefix and an inherited acceptance are not valid. The refusal
   stays the default when the setting is absent or names another ID.
3. **Restore needs a preview and a separate explicit selection (owner,
   2026-12-31).** A restore accepts a lost key only after a preview of the
   counts. It also needs a separate explicit selection of each exact lost
   key ID in that restore. The selection applies to one restore only. A
   selection from startup, from an accepted record or from an earlier
   restore does not count. The preview and the selection run before the
   restore changes live data. A change between the preview and the restore
   that can change the proof refuses the restore, also when the counts stay
   the same.
4. **Only proven historical event logs, obsolete plans and job logs qualify
   (owner, 2026-12-31).** The server proves from the stored records and their
   references that every item under the lost key ID has one of three uses.
   - A historical event log belongs to an update that ended. The update is
     not active, not the replay base of an active journal and not waiting
     for a replay.
   - An obsolete plan is not active. It is not current, not waiting for
     approval, not queued or claimed for apply and not usable for a new apply
     or replay.
   - A job log is a job log version attached only to a job log.

   Any data key, installation data key, namespace data key, session key
   version, idempotency server key, state item, checkpoint, active plan,
   secret, unknown material or mixed use refuses the whole key ID. No record
   under the key ID may protect such a use.
5. **Audit the loss, mark unreadable items and prohibit replay (owner,
   2026-12-31).** The server writes one audit entry for each accepted lost
   key. The entry names the actor, the time, the source, the ID and the
   counts. It holds no key bytes. The server marks each item key under the
   accepted key as unreadable. A read of a marked item returns an error. It
   never returns an empty value, an empty list or "not found". The lists
   keep the metadata and the unreadable marker. The server refuses a replay,
   apply, approval, rebuild or other use of the content of an unreadable
   item. When a server holds the key and proves that the item opens, it
   clears the mark in an audited transaction.
6. **Required retained evidence needs an independently readable copy
   (owner, 2026-12-31).** A live change record, incident record, retention
   rule or hold can name an item under the lost key as required retained
   evidence. The exception stays blocked unless an independently readable
   copy exists for each such item. The copy opens without the lost key and
   its digest matches the item. An operator statement or a content label
   never replaces the copy. The refusal names each blocked item.
7. **Loss is never authorized deletion (owner, 2026-12-31).** An accepted
   lost key creates no redaction, shred, purge, tombstone or deletion
   ledger. It deletes no row, key or blob. It changes no key, blob or wrapper
   ID. A cleanup, scrub, retention sweep or delete request follows only its
   own rules. The lost key never authorizes a deletion.
8. **No change to a missing key blob (owner, 2026-12-31).** This decision
   changes only ADR 151 decision 9 and ADR 217 decisions 21 and 23. ADR 151
   decision 22 and ADR 30 decision 8 stay unchanged. This decision does not
   answer the open question about a missing or damaged key blob of a marked
   item key.

## Consequences

- A start and a restore can recover an installation when only historical
  event logs, obsolete plans or job logs depend on a lost key. The exact
  setting, preview, selection, proof, mark, audit and retained-evidence
  rules apply.
- A key that protects state, secrets, an active plan, installation or
  namespace data keys, unknown material or a mixed use stays a refusal.
- The accepted item keys and their blobs stay for a later repair when
  someone finds a copy of the key. The exception never makes them empty,
  deleted or redacted.
- The amendment is narrow. Any other exception needs an owner decision,
  including a missing or damaged key blob of a marked item key.
