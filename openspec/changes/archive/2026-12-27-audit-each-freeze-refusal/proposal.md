# Audit each freeze refusal of a queued job

## Why

An operator can see which freeze holds a queued job in the jobs API. After
#5936 the audit log cannot tell the operator whether the next pass checked
the job and refused dispatch again. Restore the rule in
`90416ae32:openspec/specs/freeze-manage/spec.md`, lines 107–109.

## What Changes

- Write one denial for each queued job that a freeze refuses in each pass.
- Keep the wait and its holder until they change or dispatch clears them.
- Keep the existing fences, failure handling and rules for other waits.

## Capabilities

### Modified Capabilities

- `freeze-manage`: count denials by job and pass.

## Impact

The change affects the job reconciler and the jobs reference. Check the
audit counts and job versions on SQLite and PostgreSQL over two passes.

## ADR check

ADR 103 decision 4 (without an owner tag) says “A queued job waits with
the reason `frozen`, and dispatches after the freeze ends.” The
[ADR index](../../../docs/adr/INDEX.md) lists ADR 103 with 110, 126, 128,
138, 141, 142, 146, 148, 190, 212, 213, 222, 224, 225, 227, 299, 384 and
401. ADR 141 extends decision 4 to scheduled freezes, with 149, 210 and
213. Keep the same wait and dispatch rules for both sources of a freeze.
The count comes from the archived design, which has no owner tag.

## Agent decisions

These are implementation decisions. They have no new owner approval.

- Restore decision 6 of `2026-12-05-add-job-service-routes-start-freeze-manage`:
  “There is no dedupe: a job that a freeze refuses in ten passes has ten entries.”
  This reverses the count in #5936 (part of #1374). See the
  [OWASP logging guidance](https://cheatsheetseries.owasp.org/cheatsheets/Logging_Cheat_Sheet.html)
  on access failures and log capacity. For N jobs refused in P passes, budget
  for N × P entries. This costs more storage and writes during long freezes.
  Each entry shows a separate refusal. The wait display stays stable.
- Use the existing transaction for a changed wait and its denial. Use the
  fenced denial write if the wait stays the same or cannot be saved.
  A runner claim in #5930 is a separate attempt. Its wait must not suppress
  a later reconciliation denial. This change needs no claim code.

## Open questions

none

The archived design answers how often to log a refusal. The existing
wait transaction answers how to avoid a second write in that pass.
The claim path in #5930 concerns a different attempt.
